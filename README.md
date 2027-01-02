# Traefik Cloudflare DNS & Tunnel Sync

A Traefik **provider plugin** that publishes the hostnames of your Traefik routers to
Cloudflare. It reads Traefik's own API, so it sees hostnames from Docker labels, the file
provider and `defaultRule` alike. Each hostname is published either as a DNS record
pointing at your public IP (DDNS), or through a Cloudflare Tunnel, depending on the
entrypoint its router uses. Records and tunnel routes it created are removed once they
are no longer needed.

Listed in the Traefik Plugin Catalog:
[Cloudflare DNS & Tunnel Sync](https://plugins.traefik.io/plugins/6abf65481c6f05d528c5996d/cloudflare-dns-and-tunnel-sync).

> **Status:** feature-complete for v0.1.0 (DDNS with optional IPv6, Cloudflare Tunnel,
> pruning). See [CHANGELOG.md](CHANGELOG.md), [PLAN.md](PLAN.md) for the design, and
> [docs/releasing.md](docs/releasing.md) for publishing to the plugin catalog.

**Requires Traefik v3.7.13 or later**; tested on v3.8.3 (Yaegi v0.16.3). It runs on Traefik's
default plugin runtime (Yaegi v1); the experimental Yaegi v2 runtime in v3.8
(`experimental.defaultRuntimeVersion: v2`) is not tested yet.
The plugin only reads `/api/http/routers` and `/api/tcp/routers`, so Traefik's API must
be enabled (see [Setup](#setup)).

## How it decides what to do

1. **Discover:** every enabled HTTP router's `Host(...)` names, from all providers.
   `HostRegexp`, wildcards and negated matchers (`!Host(...)`) are skipped. Optionally also the routers' `tls.domains`
   (`traefikApi.includeTlsDomains`) and TCP routers' `HostSNI(...)` names
   (`traefikApi.includeTcpRouters`).
2. **Mode by entrypoint:** each host gets the mode of the entrypoints its routers use,
   via `entryPointModes` (unlisted entrypoints use `defaultMode`):
   - `ddns`: an `A` record pointing at the public IPv4 address, and/or an `AAAA` record
     with `ddns.ipv6: true`. Proxied unless the host is on an entrypoint in
     `ddns.dnsOnlyEntryPoints` or is used by a TCP router; the Cloudflare proxy only
     handles HTTP(S).
   - `tunnel`: a proxied `CNAME` to `<tunnel-id>.cfargotunnel.com`, plus a public-hostname
     (ingress) rule on the tunnel sending the host to Traefik
   - `none`: never published

   If a host's routers use entrypoints with *different* modes, it is left untouched and
   logged as a conflict. So is a TCP host on a tunnel entrypoint, because the tunnel
   carries HTTP only.
3. **Zone:** the longest Cloudflare zone name the host ends with, across every zone the
   token can see. So `app.example.com` and `app.example.net` each land in their own
   zone of the same account. Restrict this with `cloudflare.zones`.
4. **Safety:**
   - Hosts matching `exclude` are never touched.
   - Records are only changed or deleted if they carry this instance's comment format:
     by default: `managed-by=cfsync instance=<instanceId>`, or if set, the format in
     `cloudflare.comment` (see [Record comments](#record-comments)). An existing record
     pointing somewhere else is left alone and logged, with a hint when it can be taken
     over:
     - `adopt: true` takes over existing address records (`A`/`AAAA`), replacing them
       with the tunnel `CNAME` for tunnel hosts, and `CNAME`s that already point at the
       tunnel.
     - `adoptFrom: [example.com]` takes over `CNAME`s pointing at the listed targets,
       repointing them in place. This is for migrating a "every subdomain is a `CNAME` to
       the apex" setup; see [Migrating existing records](#migrating-existing-records).
     - Anything else (for example a `CNAME` to another service) is never replaced.
     - At the zone apex, `MX`, `TXT` and other non-address records don't block the tunnel
       `CNAME` (Cloudflare flattens it); only `A`, `AAAA` and `CNAME` records there do.
   - An existing tunnel rule for the host that differs from what the plugin would write
     also blocks the host (unless `adopt: true`).
   - Changing a host's mode (moving its router to another entrypoint) swaps the `A` record
     and the tunnel `CNAME` + rule, but only for records this instance owns.
5. **Prune:** when a host disappears from Traefik, or its entrypoint moves to mode `none`,
   the record this instance created is deleted after `pruneGrace` (15 min), together with
   its tunnel rule. The wait covers container restarts and Traefik loading its providers at
   startup. The grace period only starts once the same host list has been seen
   `pruneSettlePolls` (3) polls in a row, so a partial list while Traefik starts schedules
   nothing. Nothing is pruned while discovery returns no hosts at all.

If public-IP detection fails for one family, that family's records are left as they are
until detection works again; the other family carries on.

Cloudflare is only called when something changed (the host list, modes, comments, or public IP),
when the last attempt failed, when a pending deletion is due, or every `verifyInterval`.

### Tunnel ingress rules

For a remotely-managed tunnel (created in the dashboard or via the API, run with
`cloudflared tunnel run --token ...`), the plugin edits the tunnel's public-hostname rules
directly:

- It adds `{hostname, service}` for each tunnel host. `service` is `tunnel.service`, or
  `tunnel.entryPointServices.<entrypoint>`: Traefik's tunnel entrypoint as cloudflared
  reaches it, e.g. `http://traefik:8081`. For an `https://` service it also sets
  `originServerName` to the hostname, so Traefik serves the right certificate.
- New rules go before any wildcard rule, so the wildcard can't hide them, and before the
  catch-all, which always stays last.
- Your other rules, path rules, and all other tunnel settings are left exactly as they were.
- A rule is only removed together with the `CNAME` this instance owns for the host, so
  ownership survives restarts. The config is only written when something changed.
- Rules keep being maintained while `tunnel.id` and `cloudflare.accountId` are set, even if
  no entrypoint uses tunnel mode any more, so rules of pruned hosts are still removed.

For a **locally-managed** tunnel (`config.yml`), set `tunnel.manageIngress: false`. The
plugin then only creates the `CNAME`s, and you route hostnames to Traefik in `config.yml`,
e.g. with a wildcard rule. The plugin warns if it detects a locally-managed tunnel while
`manageIngress` is on.

## Setup

1. Create a Cloudflare API token with **Zone → Zone → Read** and **Zone → DNS → Edit**,
   for all zones or just the ones you want managed. For tunnel mode, also add
   **Account → Cloudflare Tunnel → Edit**.

2. Enable the API on a loopback entrypoint, so the plugin can read it from inside Traefik:

   ```yaml
   entryPoints:
     traefik:
       address: "127.0.0.1:8080"
   api:
     insecure: true
   ```

3. Add the plugin to the static configuration. Start with `dryRun: true` and check the log:

   ```yaml
   experimental:
     plugins:
       cfsync:
         moduleName: github.com/KaHooli/Traefik-plugin-cloudflare-ddns
         version: v0.2.2   # once published; until then use localPlugins (below)

   providers:
     plugin:
       cfsync:
         dryRun: true
         entryPointModes:
           tunnel: tunnel        # an entrypoint only cloudflared connects to
           lan: none
         exclude:
           - "mail.example.com"
           - "*.mx.example.com"
         cloudflare:
           apiTokenFile: /run/secrets/cf_api_token
           accountId: "<account-id>"        # tunnel mode only
         tunnel:
           id: "<tunnel-uuid>"
           service: http://traefik:8081     # the tunnel entrypoint, as cloudflared sees it
   ```

   Then put a router on the `tunnel` entrypoint (e.g. the label
   `traefik.http.routers.app.entrypoints=tunnel`) to publish it through the tunnel.

   For local development, mount this repository at
   `/plugins-local/src/github.com/KaHooli/Traefik-plugin-cloudflare-ddns` and use
   `experimental.localPlugins.cfsync.moduleName` instead.
   [`examples/`](examples) has a complete `docker-compose.yml`.

Log lines are prefixed with `[plugin-cfsync]`:

```
discovered 5 host(s) from 6 router(s)
  ddns   files.example.com <- file-app@file
  ddns   legacy.example.com <- legacy@file
  tunnel tun.example.com <- tunnelled@file
public IPv4 is 203.0.113.10
create A files.example.com -> 203.0.113.10 (proxied=true) [zone example.com]
skip legacy.example.com: foreign A record exists (-> 192.0.2.50); set adopt: true to take it over
tunnel ingress: add app.example.com -> http://traefik:8081
create CNAME app.example.com -> 6ff42ae2-....cfargotunnel.com (proxied=true) [zone example.com]
temp.example.com no longer served; A 203.0.113.10 will be deleted in 15m0s
```

## Migrating existing records

A common hand-made setup is one `A` record on the apex (kept current by some DDNS tool)
and a `CNAME` to the apex for every subdomain. To move all of those hosts behind a tunnel
instead:

```yaml
providers:
  plugin:
    cfsync:
      dryRun: true                     # check the plan first
      defaultMode: tunnel
      adoptFrom: ["example.com"]       # CNAMEs pointing here are repointed to the tunnel
      adopt: true                      # stray A/AAAA records are replaced too
      exclude:
        - "plex.example.com"           # hosts that must stay direct keep their records
```

Each matching `CNAME` is updated in place to `<tunnel-id>.cfargotunnel.com` and gets the
ownership marker, so DNS never has a gap and the plugin manages it (and prunes it) from
then on. `CNAME`s pointing anywhere else, and excluded hosts, are untouched. Excluded hosts
still rely on the apex `A` record, so keep whatever updates it running.

### Record comments

Every managed record carries a comment, which is also how the plugin recognises its own
records. By default it is `managed-by=cfsync instance=<instanceId>`. Set
`cloudflare.comment` to choose another format, for example to see in the Cloudflare
dashboard what each record is for:

```yaml
cloudflare:
  instanceId: server1
  comment: "{service} @ {instance}"     # e.g. "blog @ server1"
```

| Placeholder | Value |
| --- | --- |
| `{instance}` | `cloudflare.instanceId` (required in every format) |
| `{service}` | Traefik service name(s) of the host's routers, without `@provider` |
| `{router}` | Router name(s), as Traefik's API shows them (e.g. `blog@docker`) |
| `{provider}` | Provider(s) of the host's routers (`docker`, `file`, ...) |
| `{host}` | The record's hostname |
| `{mode}` | `ddns` or `tunnel` |

Several values (a host served by more than one router) are joined with commas, sorted. In
service, router and provider names, spaces, `=` and control characters are written as `_`;
a missing value is written as `-`.

The safest formats keep the default marker and add to it, for example
`managed-by=cfsync instance={instance} {service}`. They can't be mistaken for a comment you
wrote yourself, can be changed freely, and older versions of the plugin recognise them too.
For shorter formats like the one above, and try them with `dryRun: true` first:
With `prune` on, a record that fits the format but whose host Traefik doesn't serve is deleted.

- **Ownership:** a record is owned by this instance when it is an `A`, `AAAA` or `CNAME` record
  and its comment fits the format, with this instance's ID, the record's own hostname and
  any service, router and provider. That includes records you made by hand, so pick a
  format you wouldn't write yourself on other records.
- **Several instances on one account:** use the same format on all of them, with different
  `instanceId`s. With mixed formats, a service named like another instance could make its
  record look like that instance's. `{instance}` must be separated from `{service}`, `{router}` and
  `{provider}` by a space or `=`, so that instance `home` can't mistake the records of
  `home-2` for its own. Formats like `{instance}-{service}` are rejected.
- **Changing the format:** records with the default marker always stay owned and are
  rewritten. When you change from a format without it to any other, or back to the default,
  list the old one in `cloudflare.previousComments` until the records have been rewritten.
  Otherwise they count as someone else's and are neither updated nor pruned:

  ```yaml
  cloudflare:
    comment: "{host} ({mode}) by {instance}"
    previousComments:
      - "{service} @ {instance}"
  ```

- **Updates:** a comment that changes, for example because a service was renamed, is
  rewritten on the next poll. With the default format, text you add after the marker is
  left alone until the record itself needs an update.
- **Length:** Cloudflare allows 100 characters on Free zones and 500 on Pro, Business and
  Enterprise. The plugin uses each zone's own limit, or 100 if Cloudflare doesn't report
  the plan. A host whose comment would be longer gets the default marker instead, and this
  is logged.

## Configuration

| Option | Default | Description |
|---|---|---|
| `dryRun` | `false` | Log changes without making them |
| `pollInterval` | `30s` | How often to read the Traefik API (min `5s`) |
| `verifyInterval` | `1h` | Full Cloudflare check even when nothing changed |
| `defaultMode` | `ddns` | Mode for entrypoints not in `entryPointModes` |
| `entryPointModes` | — | Map of entrypoint → `ddns` / `tunnel` / `none` |
| `exclude` | — | Hostname globs (`*` matches across dots) never touched |
| `adopt` | `false` | Take over existing `A`/`AAAA` records, `CNAME`s to the tunnel, and differing tunnel rules |
| `adoptFrom` | — | `CNAME` targets whose `CNAME`s may be taken over and repointed (e.g. your zone apex) |
| `prune` | `true` | Delete owned records whose host is gone |
| `pruneGrace` | `15m` | How long a host must be gone before deletion |
| `pruneSettlePolls` | `3` | Polls in a row with the same host list before missing hosts start their grace period |
| `entryPoints` / `providers` | all | Only *discover* routers on these entrypoints / from these providers |
| `traefikApi.includeTlsDomains` | `false` | Also publish routers' `tls.domains` (main and SANs; wildcards skipped) |
| `traefikApi.includeTcpRouters` | `false` | Also publish TCP routers' `HostSNI` names (always DNS-only) |
| `traefikApi.url` | `http://127.0.0.1:8080/api` | Traefik API base URL |
| `traefikApi.username` / `password` | — | Basic auth for the API |
| `traefikApi.insecureSkipVerify` | `false` | For an `https` API URL with a self-signed cert |
| `traefikApi.timeout` | `10s` | Per-request timeout |
| `cloudflare.apiToken` / `apiTokenFile` | — | API token, or a file containing it (e.g. a Docker secret) |
| `cloudflare.zones` | all visible | Allow-list of zone names |
| `cloudflare.accountId` | — | Account owning the tunnel (needed to manage ingress) |
| `cloudflare.instanceId` | `traefik` | Ownership marker; use different values for several Traefik hosts on one account |
| `cloudflare.comment` | `managed-by=cfsync instance={instance}` | Comment format for managed records; must contain `{instance}`. See [Record comments](#record-comments) |
| `cloudflare.previousComments` | — | Earlier `cloudflare.comment` formats whose records are still this instance's |
| `ddns.ipv4` | `true` | Publish `A` records |
| `ddns.ipv6` | `false` | Publish `AAAA` records |
| `ddns.ipSources` | ipify, AWS, ifconfig.me | Plain-text public-IPv4 URLs, tried in order |
| `ddns.ipv6Sources` | api6.ipify.org, v6.ident.me | Plain-text public-IPv6 URLs, tried in order |
| `ddns.staticIp` / `staticIpv6` | — | Use this address instead of detecting it |
| `ddns.ipInterval` | `5m` | How often to re-detect the public IP (min `30s`) |
| `ddns.proxied` | `true` | Cloudflare proxy (orange cloud) on records |
| `ddns.ttl` | `1` (auto) | TTL for unproxied records (`30`–`86400`) |
| `ddns.dnsOnlyEntryPoints` | — | Entrypoints whose hosts are published without the proxy (grey cloud) |
| `tunnel.id` | — | Tunnel UUID; required when any entrypoint uses `tunnel` |
| `tunnel.manageIngress` | `true` | Maintain the tunnel's public-hostname rules (remotely-managed tunnels) |
| `tunnel.service` | — | Where cloudflared sends traffic, e.g. `http://traefik:8081` |
| `tunnel.entryPointServices` | — | Per-entrypoint override of `tunnel.service` |
| `tunnel.originServerName` | `true` | For `https://` services, send the hostname as TLS SNI |
| `tunnel.noTLSVerify` | `false` | For `https://` services, skip certificate verification |

Traefik's static file config doesn't expand `${VARS}`, and Traefik reads static config
from only one source (file, environment *or* CLI flags), so `TRAEFIK_PROVIDERS_PLUGIN_...`
variables are ignored when you use a config file. Prefer `apiTokenFile` with a Docker secret.

## Development

```sh
go test -race ./...
# Traefik runs plugins in the Yaegi interpreter; always also run:
go install github.com/traefik/yaegi/cmd/yaegi@v0.16.3
# from a GOPATH layout: $GOPATH/src/github.com/KaHooli/Traefik-plugin-cloudflare-ddns
GO111MODULE=off yaegi test -v .
```

Yaegi behaves differently from Go in a few ways that matter here. See
[docs/spike-results.md](docs/spike-results.md#yaegi-pitfalls-found).

CI also runs `.github/scripts/catalog_smoke.py`, which loads the plugin in a real Traefik
with `.traefik.yml`'s `testData`, the same way the plugin catalog does.

## License

[Apache License 2.0](LICENSE)
