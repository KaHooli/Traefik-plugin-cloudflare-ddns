#!/usr/bin/env python3
"""Watch for new Traefik releases and report whether the plugin still works.

Used by .github/workflows/traefik-watch.yml. Subcommands:

  detect [version]       Print GitHub step outputs: new=<tag> and tested=<tag> when
                         there is a Traefik release newer than the one CI tests
                         (TRAEFIK_VERSION in ci.yml) that has no issue yet, or
                         skip=<reason>. With a version, check that tag anyway.
  diff <old> <new> <out> Compare the Traefik source between two tags in the areas
                         the plugin depends on. Writes a Markdown section to <out>
                         and prints step outputs: watched_changed, yaegi,
                         yaegi_changed, runtime_changed.
  report                 Write the issue body from the step results (read from
                         environment variables) and open the issue.

Needs git and an authenticated gh CLI (GH_TOKEN).
"""
import json
import os
import re
import subprocess
import sys
import tempfile

TRAEFIK_REPO = "traefik/traefik"
ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
CI_WORKFLOW = os.path.join(ROOT, ".github", "workflows", "ci.yml")

# What the plugin depends on: the API it reads, the router config and rule
# syntax it parses, the provider-plugin loader and the default Yaegi runtime.
WATCHED_PATHS = [
    "pkg/api",
    "pkg/config/runtime",
    "pkg/config/dynamic",
    "pkg/muxer",
    "pkg/plugins",
    "pkg/config/static/experimental.go",
    ":(exclude)*_test.go",
    ":(exclude)*/fixtures/*",
]
TAG_RE = re.compile(r"^v(\d+)\.(\d+)\.(\d+)$")
MAX_DIFF_LINES = 400
# GitHub caps an issue body at 65536 characters.
MAX_DIFF_CHARS = 40000


def run(*args, cwd=None, check=True):
    return subprocess.run(args, cwd=cwd, check=check, capture_output=True, text=True).stdout


def semver(tag):
    m = TAG_RE.match(tag)
    return tuple(int(x) for x in m.groups()) if m else None


def tested_version():
    with open(CI_WORKFLOW) as f:
        m = re.search(r"TRAEFIK_VERSION:\s*(v\S+)", f.read())
    if not m:
        sys.exit("TRAEFIK_VERSION not found in " + CI_WORKFLOW)
    return m.group(1)


def newest_release():
    """Highest stable vX.Y.Z release of Traefik."""
    releases = json.loads(run("gh", "api", "repos/%s/releases?per_page=50" % TRAEFIK_REPO))
    tags = [r["tag_name"] for r in releases
            if not r["draft"] and not r["prerelease"] and semver(r["tag_name"])]
    return max(tags, key=semver) if tags else None


def issue_title_prefix(version):
    return "Traefik %s compatibility" % version


def issue_exists(version):
    prefix = issue_title_prefix(version)
    out = run("gh", "issue", "list", "--state", "all", "--limit", "20",
              "--search", '"%s" in:title' % prefix, "--json", "title")
    return any(i["title"].startswith(prefix) for i in json.loads(out))


def cmd_detect(requested):
    tested = tested_version()
    if requested:
        if not semver(requested):
            sys.exit("not a release tag: %r" % requested)
        print("new=" + requested)
        print("tested=" + tested)
        return
    newest = newest_release()
    if not newest:
        print("skip=no stable Traefik release found")
    elif semver(newest) <= semver(tested):
        print("skip=newest release %s is not newer than tested %s" % (newest, tested))
    elif issue_exists(newest):
        print("skip=an issue for %s already exists" % newest)
    else:
        print("new=" + newest)
        print("tested=" + tested)


def yaegi_versions(src, tag):
    gomod = run("git", "show", "%s:go.mod" % tag, cwd=src)
    found = dict(re.findall(r"^\s*github\.com/traefik/(yaegi(?:/v\d+)?)\s+(v\S+)", gomod, re.M))
    return found.get("yaegi", "?"), found.get("yaegi/v2", "-")


def default_runtime(src, tag):
    out = run("git", "show", "%s:pkg/config/static/experimental.go" % tag, cwd=src, check=False)
    m = re.search(r"DefaultRuntimeVersion\s*=\s*plugins\.YaegiV(\d+)", out)
    # Before the option existed (v3.7 and earlier), plugins always ran on Yaegi v1.
    return "v" + m.group(1) if m else "v1"


def migration_notes(src, tag):
    major = semver(tag)[0]
    doc = run("git", "show", "%s:docs/content/migrate/v%d.md" % (tag, major), cwd=src, check=False)
    m = re.search(r"^## %s\n(.*?)(?=^## |\Z)" % re.escape(tag), doc, re.M | re.S)
    notes = m.group(1).strip().rstrip("-").strip() if m else ""
    return notes[:15000] + ("\n\n... (truncated)" if len(notes) > 15000 else "")


def cmd_diff(old, new, out_path):
    src = tempfile.mkdtemp(prefix="traefik-src-")
    run("git", "init", "-q", src)
    run("git", "remote", "add", "origin", "https://github.com/%s.git" % TRAEFIK_REPO, cwd=src)
    run("git", "fetch", "-q", "--depth=1", "--filter=blob:none", "origin",
        "refs/tags/%s:refs/tags/%s" % (old, old), "refs/tags/%s:refs/tags/%s" % (new, new), cwd=src)

    stat = run("git", "diff", "--stat", old, new, "--", *WATCHED_PATHS, cwd=src).rstrip()
    patch = run("git", "diff", old, new, "--", *WATCHED_PATHS, cwd=src)
    old_yaegi, old_v2 = yaegi_versions(src, old)
    new_yaegi, new_v2 = yaegi_versions(src, new)
    old_rt, new_rt = default_runtime(src, old), default_runtime(src, new)
    notes = migration_notes(src, new)

    lines = ["## Source comparison (%s → %s)" % (old, new), ""]
    lines.append("| | %s | %s |" % (old, new))
    lines.append("|---|---|---|")
    lines.append("| Yaegi (default runtime v1) | %s | %s |" % (old_yaegi, new_yaegi))
    lines.append("| Yaegi v2 (opt-in) | %s | %s |" % (old_v2, new_v2))
    lines.append("| Default runtime | `%s` | `%s` |" % (old_rt, new_rt))
    lines.append("")
    lines.append("Watched paths (tests excluded): " + ", ".join(
        "`%s`" % p for p in WATCHED_PATHS if not p.startswith(":")))
    lines.append("")
    if stat:
        patch_lines = patch.splitlines()
        shown = "\n".join(patch_lines[:MAX_DIFF_LINES])
        if len(patch_lines) > MAX_DIFF_LINES:
            shown += "\n... (%d more lines)" % (len(patch_lines) - MAX_DIFF_LINES)
        if len(shown) > MAX_DIFF_CHARS:
            shown = shown[:MAX_DIFF_CHARS] + "\n... (truncated)"
        lines += ["**Changed:**", "", "```", stat, "```", "",
                  "<details><summary>Diff</summary>", "", "```diff", shown, "```", "", "</details>"]
    else:
        lines.append("**No changes** in the watched paths.")
    lines.append("")
    if notes:
        lines += ["<details><summary>Migration guide: %s</summary>" % new, "", notes, "", "</details>", ""]

    with open(out_path, "w") as f:
        f.write("\n".join(lines) + "\n")
    print("watched_changed=%s" % ("true" if stat else "false"))
    print("yaegi=%s" % new_yaegi)
    print("yaegi_changed=%s" % ("true" if old_yaegi != new_yaegi else "false"))
    print("runtime_changed=%s" % ("true" if old_rt != new_rt else "false"))


def tail(path, n=60):
    try:
        with open(path) as f:
            return "\n".join(f.read().splitlines()[-n:])
    except OSError:
        return "(no output)"


def cmd_report():
    env = os.environ
    new, tested = env["NEW"], env["TESTED"]
    smoke, yaegi = env.get("SMOKE_OUTCOME", "skipped"), env.get("YAEGI_OUTCOME", "skipped")
    watched = env.get("WATCHED_CHANGED") == "true"
    yaegi_changed = env.get("YAEGI_CHANGED") == "true"
    runtime_changed = env.get("RUNTIME_CHANGED") == "true"
    diff_ok = env.get("DIFF_OUTCOME") == "success"

    if smoke != "success" or yaegi != "success" or not diff_ok:
        verdict, summary = "❌ action needed", "A check failed. The plugin may not work on %s." % new
    elif watched or yaegi_changed or runtime_changed:
        verdict, summary = "⚠️ review needed", (
            "The plugin loaded and ran on %s, but Traefik changed code the plugin depends on. "
            "Read the comparison below before upgrading." % new)
    else:
        verdict, summary = "✅ compatible", (
            "The plugin loaded and ran on %s, and nothing it depends on changed." % new)

    mark = {"success": "✅ passed", "failure": "❌ failed", "skipped": "⏭️ skipped"}
    run_url = "%s/%s/actions/runs/%s" % (env["GITHUB_SERVER_URL"], env["GITHUB_REPOSITORY"], env["GITHUB_RUN_ID"])
    body = [
        "Traefik [%s](https://github.com/%s/releases/tag/%s) is out. CI currently tests %s."
        % (new, TRAEFIK_REPO, new, tested),
        "",
        "**%s:** %s" % (verdict.split(" ", 1)[1].capitalize(), summary),
        "",
        "| Check | Result |",
        "|---|---|",
        "| Catalog smoke test (plugin loaded in Traefik %s) | %s |" % (new, mark.get(smoke, smoke)),
        "| `yaegi test` with Yaegi %s | %s |" % (env.get("YAEGI", "?"), mark.get(yaegi, yaegi)),
        "| Source comparison | %s |" % (mark["success"] if diff_ok else mark["failure"]),
        "",
    ]
    diff_md = env.get("DIFF_MD", "")
    if diff_ok and os.path.isfile(diff_md):
        with open(diff_md) as f:
            body.append(f.read())
    if smoke != "success":
        body += ["<details><summary>Smoke test output</summary>", "", "```",
                 tail(env.get("SMOKE_LOG", "")), "```", "", "</details>", ""]
    if yaegi != "success":
        body += ["<details><summary>yaegi test output</summary>", "", "```",
                 tail(env.get("YAEGI_LOG", "")), "```", "", "</details>", ""]
    body += [
        "---",
        "If it's compatible, bump `TRAEFIK_VERSION` in `ci.yml` and `release.yml`, the README "
        "\"tested on\" line and the CHANGELOG. Closing this issue doesn't stop the next release "
        "from being checked.",
        "",
        "[Workflow run](%s)" % run_url,
    ]

    path = os.path.join(env.get("RUNNER_TEMP", tempfile.gettempdir()), "issue.md")
    with open(path, "w") as f:
        f.write("\n".join(body) + "\n")
    title = "%s: %s" % (issue_title_prefix(new), verdict)
    url = run("gh", "issue", "create", "--title", title, "--body-file", path,
              "--assignee", env["GITHUB_REPOSITORY_OWNER"]).strip()
    print("Opened " + url)


def main():
    if len(sys.argv) < 2:
        sys.exit(__doc__)
    cmd, args = sys.argv[1], sys.argv[2:]
    if cmd == "detect":
        cmd_detect(args[0] if args else "")
    elif cmd == "diff" and len(args) == 3:
        cmd_diff(*args)
    elif cmd == "report":
        cmd_report()
    else:
        sys.exit(__doc__)


if __name__ == "__main__":
    main()
