# Zoraxy Mesh v0.2.0-alpha

Maintained by Adeel Ahmad ([@adeelahmad](https://github.com/adeelahmad)).

This is an experimental active-active **configuration replication and local activation** tool, not a production-certified Zoraxy/Cloudflare HA plugin.

**New in v0.2:** optional standalone activation with local drain/restart/readiness/resume, JSON validation for Zoraxy proxy configuration, and a local connector readiness monitor. See the [deployment guide](docs/DEPLOYMENT.md) for a systemd setup, Cloudflare replica topology, and acceptance checks. Native plugin mode still requires manual reload. It implements the documented Zoraxy utility plugin introspection/configure arguments and embeds a management UI. It has no external Go dependencies.

## Build / install on a test instance

Go 1.23+. `go test -race ./...` and `go build -o zoraxy-mesh .`.
Place the resulting executable in `plugins/zoraxy-mesh/zoraxy-mesh` (adjust the plugin directory to your installation), make it executable, restart Zoraxy if required, then enable the plugin. `./zoraxy-mesh -introspect` prints metadata. Standalone test mode: `./zoraxy-mesh -state /absolute/path/to/mesh-state -ui-port 19444`. Visit `http://127.0.0.1:19444/ui/` on the same host. Zoraxy's own management authentication must be enabled; standalone UI is loopback-only and has no separate login. Native plugin lifecycle / reverse-proxied UI has not been integration-tested against Zoraxy.

## Setup

The first start creates `mesh-state/config.json` beside the executable (override using `ZORAXY_MESH_STATE`). Stop the plugin before editing this file. Start with an isolated test directory and backups. Configure the listener on each node's LAN/overlay address, never publish it to the internet, and allow the port only from trusted mesh nodes. Publish that TCP port from the container if necessary. Scope names must be identical on participating nodes; absolute roots may differ. A scope is opt-in locally, and all authenticated peers can read all enabled scopes. Only pair mutually trusted administrators/nodes; revoking one peer does not revoke copies held by other nodes. Never configure directories containing executable content or secrets unless explicitly intended. The mesh identity and state must stay local, private and backed up.

Example for a **test directory** (create the directory first, use its physical absolute path, without symlinks):

```json
{"listen":"0.0.0.0:19443","interval_seconds":5,"scopes":{"proxy":{"root":"/srv/mesh-test/proxy","extensions":[".config",".json"],"exclude":["root.config"]}},"peers":[],"paused":false}
```

Run on two nodes, exchange the dashboard's SHA-256 certificate fingerprints through a trusted channel, and add each other's `https://LAN-IP:19443` address and verified fingerprint. Pair both directions. For more nodes, pair each with multiple others for redundant transitive propagation. One node also works with no peers. To seed an existing cluster, use a single source with the other scoped directories initially empty (in a test environment), otherwise differing initial files are treated as concurrent changes. Do not reset state or reuse a scope name for different data. Use a dedicated scope per plugin when desired. To test Cloudflare plugin configuration, use a sanitized copy first, not a live credential-bearing file.

## Replication behavior

Every five seconds by default, scan configured paths, detect create/update/delete and reconcile full state with peer snapshots. TLS 1.3 mutually authenticated by pinned Ed25519 certificates. Version vectors and deletion tombstones propagate through peers. Different files merge independently; concurrent differing versions of a file remain unapplied until an administrator chooses a version. Existing local versions can remain different during a partition; this is eventual consistency, not consensus. Identical file contents converge without a user choice. State is persisted locally; writes are atomic per file, not per group. Limits: 2 MiB/file, 48 MiB serialized state, 10,000 records, 128 clock members/concurrent versions. JSON extension syntax is checked; no Zoraxy-specific schema validation. Keep backups; no snapshot history, automatic rollback or tombstone compaction. No third-party peer discovery, no one-time pairing invitations, no automatic revocation broadcast. State includes file contents in plaintext at rest protected by local filesystem permissions, not encryption at rest. Do not run multiple processes against one mesh state directory.

## Zoraxy / Cloudflare deployment requirements and limitations

Zoraxy stores HTTP proxy rules in hostname-based `.config` files. Locate the actual directory in your version and use a dedicated scope. File replication alone does not activate a live rule. The UI flags changes requiring manual reload; do not assume a file write is a successful proxy deployment. Standalone v0.2 can perform a locally configured restart and readiness probe; verify this against your installed Zoraxy version before production; keep databases, node UUID, listener bindings, local credentials, logs, and plugin binaries outside shared scopes. Avoid editing the same configuration files directly while the runtime is writing them. Do not use on live deployments without backup/testing.

For Cloudflare, configure one remotely managed tunnel UUID, and run one connector per eligible host using its tunnel token. All replicas must route to an equivalent local Zoraxy listener. Keep connector-specific settings and account-wide management API tokens local; distribute credentials separately. Existing fcannizzaro/zoraxy-cloudflare-tunnel plugin manages a single remote tunnel and stores API credentials in `cloudflare-tunnel.json`; do not blindly replicate the entire file. A future Cloudflare-specific adapter must synchronize only shared desired fields, preserve local fields, coordinate one writer for Cloudflare API updates, and only allow connector traffic once the local proxy configuration is activated. Cloudflare replica availability does not check each local application's readiness; health-based routing requires an additional mechanism. Backend application HA is separate.

References:
- https://zoraxy.aroz.org/plugins/html/
- https://github.com/tobychui/zoraxy/blob/main/src/config.go
- https://github.com/fcannizzaro/zoraxy-cloudflare-tunnel
- https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/tunnel-availability/deploy-replicas/