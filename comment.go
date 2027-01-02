package cfsync

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

// default: `managed-by=cfsync instance=<id>`
const defaultCommentFormat = ownerTag + " instance={instance}"

// Placeholders a comment format may use.
var commentFields = map[string]bool{
	"instance": true, // cloudflare.instanceId
	"host":     true, // the record's hostname
	"service":  true, // Traefik service name(s) of the host's routers, without @provider
	"router":   true, // router name(s), as Traefik's API shows them
	"provider": true, // provider(s) of the host's routers (docker, file, ...)
	"mode":     true, // ddns or tunnel
}

// isFreeField reports whether a placeholder's value can't be known when
// reading a record back, so any value has to be accepted.
func isFreeField(name string) bool {
	return name == "service" || name == "router" || name == "provider"
}

type commentPart struct {
	literal string
	field   string // set for a placeholder, empty for a literal
}

// commentFormat renders the comment of a managed record, and recognises the
// comments of records this instance owns.
type commentFormat struct {
	parts      []commentPart
	instanceID string
	isDefault  bool
	// owner matches the comments of owned records. It is nil when the format
	// uses {host}, because the pattern then depends on the record's name.
	owner *regexp.Regexp
}

func parseCommentFormat(format, instanceID string) (*commentFormat, error) {
	format = strings.TrimSpace(format)
	if format == "" {
		format = defaultCommentFormat
	}
	if strings.IndexFunc(format, unicode.IsControl) >= 0 {
		return nil, fmt.Errorf("must not contain line breaks, tabs or other control characters: %q", format)
	}
	cf := &commentFormat{instanceID: instanceID, isDefault: format == defaultCommentFormat}
	rest := format
	for rest != "" {
		open := strings.IndexByte(rest, '{')
		if open < 0 {
			cf.parts = append(cf.parts, commentPart{literal: rest})
			break
		}
		if open > 0 {
			cf.parts = append(cf.parts, commentPart{literal: rest[:open]})
		}
		end := strings.IndexByte(rest[open:], '}')
		if end < 0 {
			return nil, fmt.Errorf("unclosed '{' in %q", format)
		}
		name := rest[open+1 : open+end]
		if strings.Contains(name, "{") {
			return nil, fmt.Errorf("unclosed '{' in %q", format)
		}
		if !commentFields[name] {
			return nil, fmt.Errorf("unknown placeholder {%s} in %q (known: %s)", name, format, knownCommentFields())
		}
		cf.parts = append(cf.parts, commentPart{field: name})
		rest = rest[open+end+1:]
	}

	hasInstance, hasHost := false, false
	fixed := 0 // characters in every comment, whatever the host
	for _, p := range cf.parts {
		if strings.Contains(p.literal, "}") {
			return nil, fmt.Errorf("unmatched '}' in %q", format)
		}
		fixed += utf8.RuneCountInString(p.literal)
		if p.field == "instance" {
			hasInstance = true
			fixed += utf8.RuneCountInString(instanceID)
		}
		hasHost = hasHost || p.field == "host"
	}
	if !hasInstance {
		return nil, errors.New("must contain {instance}, so instances sharing an account don't claim each other's records")
	}
	if field := cf.touchesInstance(); field != "" {
		return nil, fmt.Errorf("{instance} and {%s} need a space or '=' between them in %q, "+
			"so instance \"a\" can't claim the records of \"a-b\"", field, format)
	}

	// Zones on the Free plan have a lower limit; see recordComment.
	if fixed > paidCommentLength {
		return nil, fmt.Errorf("%q can never fit Cloudflare's %d-character limit: its fixed text and {instance} already take %d",
			format, paidCommentLength, fixed)
	}

	// Compile once even with {host}, so a bad pattern is a configuration error.
	owner, err := cf.pattern("")
	if err != nil {
		return nil, err
	}
	if !hasHost {
		cf.owner = owner
	}
	return cf, nil
}

// touchesInstance returns a free placeholder that isn't separated from
// {instance} by a space or '='. Neither can occur in an instance ID or in a
// rendered value, so with one in between, {instance} only ever matches a whole
// ID. {host} and {mode} are matched exactly and need no separator.
func (cf *commentFormat) touchesInstance() string {
	prev := "" // last {instance} or free placeholder without a separator since
	for _, p := range cf.parts {
		switch {
		case p.field == "":
			if strings.ContainsAny(p.literal, " =") {
				prev = ""
			}
		case p.field == "instance":
			if isFreeField(prev) {
				return prev
			}
			prev = p.field
		case isFreeField(p.field):
			if prev == "instance" {
				return p.field
			}
			prev = p.field
		}
	}
	return ""
}

// pattern matches every comment this format can render for a record named host.
func (cf *commentFormat) pattern(host string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteString("^")
	for _, p := range cf.parts {
		switch p.field {
		case "":
			b.WriteString(regexp.QuoteMeta(p.literal))
		case "instance":
			b.WriteString(regexp.QuoteMeta(cf.instanceID))
		case "host":
			b.WriteString("(?i:" + regexp.QuoteMeta(host) + ")")
		case "mode":
			b.WriteString("(?:" + modeDDNS + "|" + modeTunnel + ")")
		default:
			b.WriteString(`[^\s=]*`) // see cleanCommentValue
		}
	}
	b.WriteString("$")
	return regexp.Compile(b.String())
}

func knownCommentFields() string {
	var names []string
	for n := range commentFields {
		names = append(names, "{"+n+"}")
	}
	sort.Strings(names)
	return strings.Join(names, " ")
}

// render fills in the placeholders.
func (cf *commentFormat) render(values map[string]string) string {
	var b strings.Builder
	for _, p := range cf.parts {
		if p.field == "" {
			b.WriteString(p.literal)
			continue
		}
		b.WriteString(values[p.field])
	}
	return b.String()
}

// owns reports whether comment is one this format would write for a record
// named name.
func (cf *commentFormat) owns(comment, name string) bool {
	owner := cf.owner
	if owner == nil {
		var err error
		if owner, err = cf.pattern(name); err != nil {
			return false
		}
	}
	return owner.MatchString(comment)
}

// recordComment returns the comment for a target's records in zone z. If the
// configured format gives one too long for the zone's plan, it returns the
// default marker and false: a comment must never keep a host from being
// published, and the marker is always recognised as this instance's.
func recordComment(t target, z zone, s *settings) (string, bool) {
	comment := s.comment.render(commentValues(t, s.instanceID))
	if !s.comment.isDefault && utf8.RuneCountInString(comment) > z.commentLimit() {
		return ownerComment(s.instanceID), false
	}
	return comment, true
}

// commentValues are the placeholder values for a target.
func commentValues(t target, instanceID string) map[string]string {
	return map[string]string{
		"instance": instanceID,
		"host":     t.Host,
		"service":  cleanCommentValue(strings.Join(t.Services, ",")),
		"router":   cleanCommentValue(strings.Join(t.Routers, ",")),
		"provider": cleanCommentValue(strings.Join(t.Providers, ",")),
		"mode":     t.Mode,
	}
}

// cleanCommentValue replaces the characters that separate {instance} from
// other values (see touchesInstance), and control characters, which Cloudflare
// may reject. An empty value becomes "-", so a comment never starts or ends
// with a space.
func cleanCommentValue(v string) string {
	if v == "" {
		return "-"
	}
	return strings.Map(func(r rune) rune {
		if r == '=' || unicode.IsSpace(r) || unicode.IsControl(r) {
			return '_'
		}
		return r
	}, v)
}

// stripProvider removes the provider from Traefik's "name@provider" form.
func stripProvider(qualified string) string {
	if i := strings.LastIndexByte(qualified, '@'); i >= 0 {
		return qualified[:i]
	}
	return qualified
}
