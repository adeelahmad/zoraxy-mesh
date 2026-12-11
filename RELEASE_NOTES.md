# Zoraxy Mesh v0.2.0-alpha

Maintainer: Adeel Ahmad.

Adds opt-in standalone activation, persistent restart obligation, connector drain and resume, loopback HTTP readiness checks and optional monitoring, JSON validation for Zoraxy proxy scopes, failure-path tests, and a Linux systemd deployment guide. Native plugin mode continues to replicate files with manual reload. The guide explains one-time Cloudflare tunnel replica setup and optional wildcard ingress.

**Experimental only:** native integration and live Cloudflare deployments have not been verified. No automatic per-host Cloudflare DNS/API publication, database replication, distributed consensus or global atomic rollout. A single health probe does not prove every route is live. Use isolated tests and backups first. Verify binary hashes against SHA256SUMS.
