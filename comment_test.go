package cfsync

import (
	"strings"
	"testing"
	"time"
)

func TestParseCommentFormat(t *testing.T) {
	bad := map[string]string{
		"{service} @ server":                    "must contain {instance}",
		"{nope} {instance}":                     "unknown placeholder {nope}",
		"{instance} {service":                   "unclosed '{'",
		"{instance} service}":                   "unmatched '}'",
		"{instance} {Service}":                  "unknown placeholder {Service}",
		"{instance} { {service}":                "unclosed '{'",
		strings.Repeat("x", 496) + "{instance}": "can never fit",
		"{service}\n{instance}":                 "line breaks",
		// Without a separator, instance "a" would match "a-b"'s comments.
		"{instance}-{service}":        "{instance} and {service} need a space",
		"{router}/{instance}":         "{instance} and {router} need a space",
		"{provider}{instance}":        "{instance} and {provider} need a space",
		"{service}-{host}-{instance}": "{instance} and {service} need a space",
	}
	for format, want := range bad {
		if _, err := parseCommentFormat(format, "astro"); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got error %v, want %q", format, err, want)
		}
	}

	cf, err := parseCommentFormat("", "astro")
	if err != nil {
		t.Fatal(err)
	}
	if got := cf.render(map[string]string{"instance": "astro"}); got != ownerComment("astro") {
		t.Errorf("default format renders %q, want the default marker %q", got, ownerComment("astro"))
	}
}

func TestCommentFormatOwns(t *testing.T) {
	cf, err := parseCommentFormat("{service} @ {instance}", "astro")
	if err != nil {
		t.Fatal(err)
	}
	if got := cf.render(map[string]string{"service": "i", "instance": "astro"}); got != "i @ astro" {
		t.Fatalf("render = %q", got)
	}
	for comment, want := range map[string]bool{
		"i @ astro":         true,
		"two,svc @ astro":   true,
		" @ astro":          true,
		"i @ other":         false,
		"i @ astro2":        false,
		"i @ astro (by me)": false,
		"":                  false,
	} {
		if got := cf.owns(comment, "i.example.com"); got != want {
			t.Errorf("owns(%q) = %t, want %t", comment, got, want)
		}
	}

	// Regexp metacharacters in the format and the instance are literal.
	cf, err = parseCommentFormat("[{instance}] (*)", "a.b")
	if err != nil {
		t.Fatal(err)
	}
	if !cf.owns("[a.b] (*)", "x") || cf.owns("[axb] (*)", "x") {
		t.Error("metacharacters were not matched literally")
	}

	// {host} must be the record's own name.
	cf, err = parseCommentFormat("{host} via {instance}", "astro")
	if err != nil {
		t.Fatal(err)
	}
	if !cf.owns("App.example.com via astro", "app.example.com") || cf.owns("other.example.com via astro", "app.example.com") {
		t.Error("{host} was not compared with the record name")
	}
}

func customComment(c *Config) {
	c.Cloudflare.InstanceID = "astro"
	c.Cloudflare.Comment = "{service} @ {instance}"
}

func withServices(targets []target, services ...string) []target {
	for i := range targets {
		targets[i].Services = services
	}
	return targets
}

func TestPlanCustomComment(t *testing.T) {
	records := func(rs ...dnsRecord) map[string][]dnsRecord { return map[string][]dnsRecord{"z1": rs} }
	cname := func(name, comment string) dnsRecord {
		r := ownedCNAME(name)
		r.Comment = comment
		return r
	}

	t.Run("new record gets the rendered comment", func(t *testing.T) {
		res, got := runTunnelPlan(t, customComment, planInput{Targets: withServices(tunnelTargets("i.example.com"), "i")})
		expect(t, got, "create i.example.com "+testTarget)
		if c := res.Actions[0].Record.Comment; c != "i @ astro" {
			t.Errorf("comment = %q", c)
		}
	})

	t.Run("record in the format is in sync", func(t *testing.T) {
		_, got := runTunnelPlan(t, customComment, planInput{Targets: withServices(tunnelTargets("i.example.com"), "i"),
			Records: records(cname("i.example.com", "i @ astro"))})
		expect(t, got)
	})

	t.Run("a renamed service rewrites the comment", func(t *testing.T) {
		res, got := runTunnelPlan(t, customComment, planInput{Targets: withServices(tunnelTargets("i.example.com"), "uploads"),
			Records: records(cname("i.example.com", "i @ astro"))})
		expect(t, got, "update i.example.com "+testTarget)
		if d := res.Actions[0].describe(); !strings.Contains(d, `comment "i @ astro" -> "uploads @ astro"`) {
			t.Errorf("describe = %q", d)
		}
	})

	t.Run("records with the default marker stay owned and are rewritten", func(t *testing.T) {
		res, got := runTunnelPlan(t, customComment, planInput{Targets: withServices(tunnelTargets("i.example.com"), "i"),
			Records: records(cname("i.example.com", ownerComment("astro")))})
		expect(t, got, "update i.example.com "+testTarget)
		if c := res.Actions[0].Record.Comment; c != "i @ astro" {
			t.Errorf("comment = %q", c)
		}
	})

	t.Run("another instance's record is foreign", func(t *testing.T) {
		_, got := runTunnelPlan(t, customComment, planInput{Targets: withServices(tunnelTargets("i.example.com"), "i"),
			Records: records(cname("i.example.com", "i @ other"))})
		expect(t, got, "skip i.example.com: foreign CNAME record exists (-> "+testTarget+"); set adopt: true to take it over")
	})

	t.Run("owned records in the format are pruned", func(t *testing.T) {
		_, got := runTunnelPlan(t, customComment, planInput{Discovered: 1, Targets: withServices(tunnelTargets("i.example.com"), "i"),
			Records: records(cname("i.example.com", "i @ astro"), cname("gone.example.com", "gone @ astro"), cname("hand.example.com", "my notes"))})
		expect(t, got, "pending-delete gone.example.com "+testTarget)
	})

	t.Run("a comment over Cloudflare's limit falls back to the default marker", func(t *testing.T) {
		in := planInput{Targets: withServices(tunnelTargets("i.example.com"), strings.Repeat("s", 95))}
		res, got := runTunnelPlan(t, customComment, in)
		expect(t, got, "create i.example.com "+testTarget)
		if c := res.Actions[0].Record.Comment; c != ownerComment("astro") {
			t.Errorf("comment = %q", c)
		}
		if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "more than the 100 characters zone example.com allows") {
			t.Errorf("notes = %q", res.Notes)
		}
		in.Records = records(cname("i.example.com", ownerComment("astro")))
		_, got = runTunnelPlan(t, customComment, in)
		expect(t, got)
	})

	t.Run("the limit counts characters, not bytes", func(t *testing.T) {
		svc := strings.Repeat("ü", 92) // 100 characters with " @ astro"
		res, _ := runTunnelPlan(t, customComment, planInput{Targets: withServices(tunnelTargets("i.example.com"), svc)})
		if c := res.Actions[0].Record.Comment; c != svc+" @ astro" {
			t.Errorf("comment = %q", c)
		}
	})

	t.Run("{host} scopes pruning to the record's own name", func(t *testing.T) {
		byHost := func(c *Config) {
			c.Cloudflare.InstanceID = "astro"
			c.Cloudflare.Comment = "{host} via {instance}"
		}
		_, got := runTunnelPlan(t, byHost, planInput{Targets: tunnelTargets("i.example.com"),
			Records: records(cname("i.example.com", "i.example.com via astro"), cname("gone.example.com", "gone.example.com via astro"),
				cname("copied.example.com", "i.example.com via astro"))})
		expect(t, got, "pending-delete gone.example.com "+testTarget)
	})

	t.Run("router, provider and mode are rendered", func(t *testing.T) {
		c := testConfig()
		c.Cloudflare.Comment = "{mode}:{provider}:{router} @ {instance}"
		tg := target{Host: "i.example.com", Mode: modeTunnel, Routers: []string{"blog@docker"}, Providers: []string{"docker"}}
		if got, fits := recordComment(tg, zoneCom, mustSettings(t, c)); got != "tunnel:docker:blog@docker @ traefik" || !fits {
			t.Errorf("comment = %q, fits = %t", got, fits)
		}
	})

	t.Run("other record types are never owned", func(t *testing.T) {
		txt := foreign("TXT", "note.example.com", "v=1")
		txt.Comment = "verification @ astro"
		mx := foreign("MX", "mx.example.com", "mail.example.org")
		mx.Comment = ownerComment("astro")
		_, got := runTunnelPlan(t, customComment, planInput{Discovered: 1, Records: records(txt, mx)})
		expect(t, got)
	})

	t.Run("previous formats stay owned", func(t *testing.T) {
		previous := func(c *Config) {
			customComment(c)
			c.Cloudflare.Comment = "" // back to the default
			c.Cloudflare.PreviousComments = []string{"{host} by {instance}", "", "{service} @ {instance}"}
		}
		res, got := runTunnelPlan(t, previous, planInput{Targets: tunnelTargets("i.example.com"),
			Records: records(cname("i.example.com", "i @ astro"), cname("gone.example.com", "gone.example.com by astro"),
				cname("other.example.com", "i @ other"))})
		expect(t, got, "update i.example.com "+testTarget, "pending-delete gone.example.com "+testTarget)
		if c := res.Actions[0].Record.Comment; c != ownerComment("astro") {
			t.Errorf("comment = %q", c)
		}
	})

	t.Run("text added to the default marker is kept", func(t *testing.T) {
		annotated := cname("i.example.com", ownerComment("traefik")+" used by Bob")
		_, got := runTunnelPlan(t, nil, planInput{Targets: tunnelTargets("i.example.com"), Records: records(annotated)})
		expect(t, got)
	})
}

// Whatever the format and values, an instance must recognise its own comments
// and no other instance's.
func TestCommentOwnershipIsExact(t *testing.T) {
	formats := []string{
		"", "{instance}", "{service} @ {instance}", "{instance}: {service}", "{service}={instance}",
		"{service} {instance} {router}", "{host}-{service} {instance}", "{service}.{host} {instance}",
		"{host}-{instance}", "{instance}-{host}", "{mode}-{instance}", "{instance}{mode}",
		"[{provider}] {instance} ({router}, {mode})",
	}
	instances := []string{"a", "b", "a-b", "b-a", "a-b-a", "a.b", "a,b", "ddns", "a-ddns", "tunnel-a"}
	names := []string{"web", "my-app", "a", "b", "a-b", "x a y", "x=a", "a b", ""}

	for _, format := range formats {
		parsed := make(map[string]*commentFormat)
		for _, id := range instances {
			cf, err := parseCommentFormat(format, id)
			if err != nil {
				t.Fatalf("%q: %v", format, err)
			}
			parsed[id] = cf
		}
		for _, writer := range instances {
			for i, name := range names {
				tg := target{Host: "app.example.com", Mode: modeDDNS, Services: []string{name},
					Routers: []string{names[len(names)-1-i] + "@docker"}, Providers: []string{"docker", "file"}}
				comment := parsed[writer].render(commentValues(tg, writer))
				if comment != strings.TrimSpace(comment) {
					t.Errorf("%q renders %q with outer spaces", format, comment)
				}
				for _, reader := range instances {
					if got := parsed[reader].owns(comment, tg.Host); got != (reader == writer) {
						t.Errorf("format %q: instance %q owns %q of %q = %t", format, reader, comment, writer, got)
					}
				}
			}
		}
	}
}

func withService(r router, service string) router {
	r.Service = service
	return r
}

func TestEndToEndComment(t *testing.T) {
	e := newE2E(t, func(c *Config) {
		c.Cloudflare.InstanceID = "astro"
		c.Cloudflare.Comment = "{host}-{router} {service} @ {instance}"
	})
	comment := func(want string) {
		t.Helper()
		if got := e.cf.records("z1")[0].Comment; got != want {
			t.Errorf("comment = %q, want %q", got, want)
		}
	}
	app := rt("my-app@docker", "websecure", "Host(`app.example.com`)")
	e.traefik.set(withService(app, "my-app"))
	expect(t, e.tick(0), "create app.example.com 203.0.113.10")
	comment("app.example.com-my-app@docker my-app @ astro")

	// The record is recognised again: a verify changes nothing.
	expect(t, e.tick(time.Hour))

	// A renamed service is written on the next poll.
	e.traefik.set(withService(app, "renamed@docker"))
	expect(t, e.tick(30*time.Second), "update app.example.com 203.0.113.10")
	comment("app.example.com-my-app@docker renamed @ astro")
	expect(t, e.tick(30*time.Second))

	// A comment that no longer fits must not hold back a new IP.
	long := rt(strings.Repeat("x", 80)+"@docker", "websecure", "Host(`app.example.com`)")
	e.traefik.set(withService(app, "renamed"), withService(long, "long"))
	e.ip.set("203.0.113.99")
	expect(t, e.tick(5*time.Minute), "update app.example.com 203.0.113.99")
	comment(ownerComment("astro"))
	if !strings.Contains(e.out.String(), "note: app.example.com: cloudflare.comment gives more than the 100 characters zone example.com allows") {
		t.Errorf("fallback not logged:\n%s", e.out.String())
	}

	// Once it fits again the format is used, and the record is still pruned.
	e.traefik.set(withService(app, "renamed"))
	expect(t, e.tick(30*time.Second), "update app.example.com 203.0.113.99")
	comment("app.example.com-my-app@docker renamed @ astro")
	e.traefik.set(rt("web@docker", "websecure", "Host(`web.example.net`)"))
	expect(t, e.tick(30*time.Second), "create web.example.net 203.0.113.99")
	expect(t, e.tick(15*time.Minute), "delete app.example.com 203.0.113.99")
}

// A service change that doesn't alter any comment must not call Cloudflare.
func TestServiceRenameWithoutCommentChange(t *testing.T) {
	e := newE2E(t, nil)
	app := rt("app@docker", "websecure", "Host(`app.example.com`)")
	nas := rt("nas@file", "lan", "Host(`nas.example.com`)") // mode none
	e.traefik.set(withService(app, "app"), withService(nas, "nas"))
	e.tick(0)
	last := e.p.lastReconcile
	e.traefik.set(withService(app, "renamed"), withService(nas, "nas"))
	expect(t, e.tick(30*time.Second))
	if !e.p.lastReconcile.Equal(last) {
		t.Error("reconciled with the default format although no comment changed")
	}

	e = newE2E(t, customComment)
	e.traefik.set(withService(app, "app"), withService(nas, "nas"))
	e.tick(0)
	last = e.p.lastReconcile
	e.traefik.set(withService(app, "app"), withService(nas, "renamed"))
	expect(t, e.tick(30*time.Second))
	if !e.p.lastReconcile.Equal(last) {
		t.Error("reconciled for a host that isn't published")
	}
}

func TestCollectHostsServices(t *testing.T) {
	s := mustSettings(t, testConfig())
	routers := []router{
		{Name: "external-i@docker", Provider: "docker", Service: "i", Status: "enabled", Rule: "Host(`i.example.com`)"},
		{Name: "internal-i@docker", Provider: "docker", Service: "i", Status: "enabled", Rule: "Host(`i.example.com`)"},
		{Name: "extra@file", Provider: "file", Service: "files@file", Status: "enabled", Rule: "Host(`i.example.com`)"},
	}
	hosts, _ := collectHosts(routers, s)
	if len(hosts) != 1 {
		t.Fatalf("hosts = %v", hosts)
	}
	if got := strings.Join(hosts[0].Services, ","); got != "files,i" {
		t.Errorf("services = %q", got)
	}
	if got := strings.Join(hosts[0].Providers, ","); got != "docker,file" {
		t.Errorf("providers = %q", got)
	}
	targets := resolveTargets(hosts, s)
	v := commentValues(targets[0], "astro")
	if v["service"] != "files,i" || v["provider"] != "docker,file" || v["router"] != "external-i@docker,extra@file,internal-i@docker" {
		t.Errorf("comment values = %v", v)
	}
}

func TestCommentLimitFollowsZonePlan(t *testing.T) {
	for plan, want := range map[string]int{"": 100, "free": 100, "something_new": 100, "pro": 500, "Business": 500, "enterprise": 500} {
		z := zone{Plan: zonePlan{LegacyID: plan}}
		if got := z.commentLimit(); got != want {
			t.Errorf("plan %q: limit = %d, want %d", plan, got, want)
		}
	}

	// The same long comment in a Pro and a Free zone, through the API client.
	e := newE2E(t, customComment)
	e.cf.zones[0].Plan.LegacyID = "pro"
	e.cf.zones[1].Plan.LegacyID = "free"
	long := strings.Repeat("s", 200)
	e.traefik.set(
		withService(rt("a@docker", "websecure", "Host(`a.example.com`)"), long),
		withService(rt("b@docker", "websecure", "Host(`b.example.net`)"), long),
	)
	expect(t, e.tick(0), "create a.example.com 203.0.113.10", "create b.example.net 203.0.113.10")
	if got := e.cf.records("z1")[0].Comment; got != long+" @ astro" {
		t.Errorf("Pro zone comment = %q", got)
	}
	if got := e.cf.records("z2")[0].Comment; got != ownerComment("astro") {
		t.Errorf("Free zone comment = %q", got)
	}
	expect(t, e.tick(time.Hour))

	// Over the paid limit the marker is used there too.
	e.traefik.set(withService(rt("a@docker", "websecure", "Host(`a.example.com`)"), strings.Repeat("s", 493)),
		withService(rt("b@docker", "websecure", "Host(`b.example.net`)"), long))
	expect(t, e.tick(30*time.Second), "update a.example.com 203.0.113.10")
	if got := e.cf.records("z1")[0].Comment; got != ownerComment("astro") {
		t.Errorf("Pro zone comment over 500 = %q", got)
	}
}

func TestLongInstanceIDWithDefaultComment(t *testing.T) {
	c := testConfig()
	c.Cloudflare.InstanceID = strings.Repeat("i", 80)
	s := mustSettings(t, c)
	if got, fits := recordComment(target{Host: "a.example.com", Mode: modeDDNS}, zoneCom, s); got != ownerComment(s.instanceID) || !fits {
		t.Errorf("comment = %q, fits = %t", got, fits)
	}
}

func TestControlCharacters(t *testing.T) {
	if got := cleanCommentValue("a b=c\td\ne\x00f\x7f"); got != "a_b_c_d_e_f_" {
		t.Errorf("cleaned value = %q", got)
	}
	for _, id := range []string{"a b", "a=b", "a\tb", "a\nb", "a\u00a0b", "a\x00b"} {
		c := testConfig()
		c.Cloudflare.InstanceID = id
		if _, err := c.validate(); err == nil || !strings.Contains(err.Error(), "cloudflare.instanceId") {
			t.Errorf("instanceId %q: error = %v", id, err)
		}
	}
}

// A format that keeps the default marker can be changed without listing it in
// previousComments.
func TestFormatKeepingDefaultMarker(t *testing.T) {
	use := func(format string) func(*Config) {
		return func(c *Config) { c.Cloudflare.InstanceID, c.Cloudflare.Comment = "astro", format }
	}
	in := planInput{Targets: withServices(tunnelTargets("i.example.com"), "i")}
	res, _ := runTunnelPlan(t, use("managed-by=cfsync instance={instance} {service}"), in)
	old := res.Actions[0].Record
	if old.Comment != "managed-by=cfsync instance=astro i" {
		t.Fatalf("comment = %q", old.Comment)
	}
	in.Records = map[string][]dnsRecord{"z1": {old}}
	_, got := runTunnelPlan(t, use("{service} @ {instance}"), in)
	expect(t, got, "update i.example.com "+testTarget)
}

func TestConfigRejectsBadComment(t *testing.T) {
	c := testConfig()
	c.Cloudflare.Comment = "{service} @ astro"
	if _, err := c.validate(); err == nil || !strings.Contains(err.Error(), "cloudflare.comment") {
		t.Errorf("validate() error = %v", err)
	}

	c = testConfig()
	c.Cloudflare.PreviousComments = []string{"{instance}-{service}"}
	if _, err := c.validate(); err == nil || !strings.Contains(err.Error(), "cloudflare.previousComments") {
		t.Errorf("validate() error = %v", err)
	}
}
