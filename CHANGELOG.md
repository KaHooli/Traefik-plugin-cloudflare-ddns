# Changelog

All notable changes to this project are documented here. The format follows
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and versions follow
[Semantic Versioning](https://semver.org/).

## [Unreleased]

### Added

- `cloudflare.comment` sets the format of the comment on managed records, with the
  placeholders `{instance}` (required), `{service}`, `{router}`, `{provider}`, `{host}`
  and `{mode}`. Records with comments matching the format belong to this instance.
- `cloudflare.previousComments` lists earlier formats, so existing owned records can be updated when `cloudflare.comment` changes.

### Changed

- Only `A`, `AAAA` and `CNAME` records can count as owned. Other types are never deleted,
  even if someone copied the marker comment onto them.
- CI and the release workflow now test against Traefik v3.8.0 and Yaegi v0.16.3 (was
  v3.7.13 and v0.16.1). No code changes were needed. The README notes that the
  experimental Yaegi v2 runtime added in Traefik v3.8 is not tested yet.
- CI and the release workflow now run the catalog smoke test on Traefik v3.8.2 (was
  v3.8.0). Yaegi is unchanged at v0.16.3 and no code changes were needed.
- CI and the release workflow now run the catalog smoke test on Traefik v3.8.3 (was
  v3.8.2). Yaegi is unchanged at v0.16.3 and no code changes were needed.

## [0.2.2] - 2026-11-03

### Fixed

- Negated host matchers (`!Host(...)`, `!HostSNI(...)`, or any matcher inside `!( ... )`)
  are no longer published. The router does not serve those hosts. They are now skipped
  and logged like `HostRegexp`.

### Documentation

- README states the supported Traefik version: v3.7.13 or later (tested up to v3.7.17).

## [0.2.1] - 2026-10-02

### Fixed

- A tunnel host at the zone apex is no longer skipped because of the zone's `MX`, `TXT`
  or other non-address records. Cloudflare flattens a `CNAME` at the apex, so only `A`,
  `AAAA` and `CNAME` records there still count as conflicts.
- After a restart, Traefik can list only some routers for the first few polls; that no
  longer schedules deletions for the rest. Missing hosts only start their `pruneGrace`
  once the same host list has been seen `pruneSettlePolls` polls in a row (default 3).

### Added

- `pruneSettlePolls` setting (see above).

## [0.2.0] - 2026-10-02

### Added

- `adoptFrom`: a list of `CNAME` targets (for example the zone apex) whose `CNAME`s the
  plugin may take over. They are repointed in place (to the tunnel, or replaced by an
  `A`/`AAAA` record for DDNS hosts) and marked as owned. This migrates an existing
  "every subdomain is a `CNAME` to the apex" setup without deleting records by hand.

### Changed

- `adopt: true` now also replaces a foreign `A`/`AAAA` record with the tunnel `CNAME` for
  tunnel-mode hosts (previously such a host was skipped).
- Skip messages for foreign records now say how to take them over (`adopt` or
  `adoptFrom`) when that is possible.

## [0.1.0] - 2026-10-02

First release.

### Added

- Provider plugin that reads router hostnames from Traefik's API (Docker labels,
  file provider and `defaultRule`) and publishes them to Cloudflare.
- Mode per entrypoint (`entryPointModes`, `defaultMode`): `ddns`, `tunnel` or `none`.
- DDNS: `A` records for the public IPv4 address; opt-in `AAAA` (`ddns.ipv6`);
  fallback IP sources or static addresses; proxied by default, DNS-only for
  `ddns.dnsOnlyEntryPoints` and TCP hosts.
- Cloudflare Tunnel: proxied `CNAME` to `<tunnel-id>.cfargotunnel.com` and, for
  remotely-managed tunnels, public-hostname rules merged into the tunnel
  configuration without disturbing other rules or settings.
- Zones found by longest-suffix match across every zone the token can see, with an
  optional allow-list.
- Safety: `exclude` globs, an ownership marker comment on every record, `adopt` to
  take over existing records, and conflict detection.
- Pruning (on by default) of owned records and tunnel rules once a host has been gone
  for `pruneGrace`.
- Opt-in discovery of TCP routers' `HostSNI` names and routers' `tls.domains`.
- `dryRun`, `apiTokenFile`, and config validation with clear errors.
- Plugin catalog icon and social-sharing banner (`.assets/icon.png`,
  `.assets/banner.png`, drawn in the matching `.svg` files).
