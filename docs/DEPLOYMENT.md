# Deployment guide: Linux standalone activation

Version 0.3.0-alpha. This is an experimental configuration replication and local activation system, not a strongly consistent cluster. Test on disposable instances and maintain backups.

## 1. Install on each node

Download the correct binary and SHA256SUMS from the GitHub release. Verify the hash with sha256sum (Linux) or shasum -a 256 (macOS). On a systemd Linux host with Zoraxy already installed:

```sh
sudo install -d -m 0700 /var/lib/zoraxy-mesh
sudo install -m 0755 zoraxy-mesh-linux-amd64 /usr/local/bin/zoraxy-mesh
sudo /usr/local/bin/zoraxy-mesh -state /var/lib/zoraxy-mesh -ui-port 19444
```

Press Ctrl-C after initial startup. On ARM, select the matching release asset. Native plugin mode remains available for replication with manual activation; **do not enable native and standalone mode concurrently against the same directories or state**.

Find the actual Zoraxy HTTP proxy configuration directory (typically conf/proxy underneath its configuration root). Confirm its contents and exclude root.config and any other node-specific rules. All nodes must run compatible Zoraxy versions and share upstream reachability. Do not point at the entire Zoraxy configuration root. Keep databases, keys, certificates, plugin binaries, tokens, Mesh identity, local listen addresses and unrelated settings out of the shared scopes unless you have a separately reviewed, explicitly scoped policy.

## 2. Configure

Edit /var/lib/zoraxy-mesh/config.json while Mesh is stopped. Set a real absolute physical directory and adjust service names, local origin port and health hostname to your installation. The example below assumes Linux systemd, local Zoraxy on port 80 and a dedicated local cloudflared service. The health hostname must resolve to a known local test route returning HTTP 200; use a route that exercises the real proxy, not the Zoraxy admin interface.

```json
{
  "listen": "0.0.0.0:19443",
  "interval_seconds": 5,
  "scopes": {
    "proxy": {
      "root": "/opt/zoraxy/config/conf/proxy",
      "extensions": [".config"],
      "exclude": ["root.config"],
      "validate_json": true
    }
  },
  "peers": [],
  "paused": false,
  "activation": {
    "drain": ["/usr/bin/systemctl", "stop", "cloudflared.service"],
    "reload": ["/usr/bin/systemctl", "restart", "zoraxy.service"],
    "resume": ["/usr/bin/systemctl", "start", "cloudflared.service"],
    "health_url": "http://127.0.0.1:80/health",
    "health_host": "mesh-health.example.com",
    "health_status": 200,
    "timeout_seconds": 45,
    "monitor_connector": true
  }
}
```

These commands are local administrator configuration, not peer-supplied commands. Run Mesh as the same unprivileged service account as Zoraxy, because replicated files are created with mode 0600. Determine that account with `systemctl show zoraxy.service -p User -p Group`. If Zoraxy runs as root, first migrate it to a dedicated non-root service account on a test deployment; do not install the example service unchanged. Restrict that account to the selected scopes and named services. Transfer ownership of the Mesh state directory to that account, including its existing identity and config files, before starting the systemd unit. Do not grant access to Docker's socket or run an internet-facing management UI as root. The management UI listens on loopback and has no separate authentication; restrict local access. Use SSH port forwarding for remote administration. Restrict the peer port to trusted LAN/overlay hosts. Set state and config permissions to 0700/0600 and keep a separate backup.

For first seeding, use only one authoritative existing config directory, with clean scopes on joining nodes. Do not erase production directories to join; stage and back up first. Configure scopes before pairing. Add each peer's URL and separately verified SHA-256 certificate fingerprint through the dashboard at http://127.0.0.1:19444/ui/. Pair both directions.

## 3. Start as a service

Copy deployments/zoraxy-mesh.service into /etc/systemd/system/zoraxy-mesh.service, set User and Group to the actual non-root Zoraxy service account, and ensure that account owns the private Mesh state directory and can write the selected scopes. The unit intentionally uses `NoNewPrivileges=true`; use a narrowly scoped systemd authorization policy instead of sudo.

For example, if your Zoraxy service runs as `zoraxy`, a Polkit-enabled system can authorize only the exact operations below. Install as `/etc/polkit-1/rules.d/49-zoraxy-mesh.rules` (root-owned) after reviewing service names:

```javascript
polkit.addRule(function(action, subject) {
    if (action.id !== "org.freedesktop.systemd1.manage-units" || subject.user !== "zoraxy") return;
    var unit = action.lookup("unit");
    var verb = action.lookup("verb");
    if ((unit === "zoraxy.service" && verb === "restart") ||
        (unit === "cloudflared.service" && (verb === "start" || verb === "stop"))) {
        return polkit.Result.YES;
    }
});
```

Confirm the authorization and service-account access on a disposable deployment before enabling Mesh. Then run:

```sh
sudo systemctl daemon-reload
sudo systemctl enable --now zoraxy-mesh.service
sudo journalctl -u zoraxy-mesh.service -f
```

Configure connector service startup so it does not independently become available before Mesh has checked local readiness. In the dedicated connector arrangement, avoid automatic boot startup of cloudflared; let Mesh start it after the initial readiness check. This does not make a hard fail-closed guarantee if Mesh crashes, if a service command fails, or if external software starts cloudflared. A separate supervisor/health-aware load balancer is needed for stronger guarantees.

On Docker, NAS, OpenWrt, or macOS, use the standalone binary on a compatible OS/architecture and replace systemctl command arrays with local service-management commands. Do not mount the Docker socket into a network-facing container. These deployment variants have not been integration-tested.

## 4. Cloudflare replicas (one-time setup)

Create a dedicated tunnel and run replicas of the same tunnel on every eligible node. Optionally share a credential-bearing plugin configuration through an explicitly selected file scope as described in the README, or distribute the token separately. Configure all replicas to reach the equivalent local Zoraxy HTTP listener.

If every hostname in a dedicated domain is intentionally eligible for public ingress, use a wildcard DNS record and wildcard tunnel ingress pointing to the local Zoraxy listener. Example locally managed cloudflared ingress:

```yaml
ingress:
  - hostname: "*.example.com"
    service: http://127.0.0.1:80
  - service: http_status:404
```

Configure the tunnel credentials and DNS separately using Cloudflare's official docs. For a remotely managed tunnel, configure equivalent published application routing if supported in your account. Do not use a broad wildcard over a private namespace or expose a default/root proxy, admin UI, or services that were meant to remain private. Enforce Cloudflare Access and Zoraxy authorization for each protected site and test unknown hostnames are rejected. If public exposure must be individually approved, use explicit Cloudflare hostname routes instead of a wildcard; this version does not automatically create DNS records or edit Cloudflare's API.

Cloudflare routes across available connectors, but replica availability is not application health-based balancing. Mesh optionally withdraws the local connector when the selected local probe fails. A single health route does not verify every backend. Mesh only copies selected local files; it does not call Cloudflare APIs. Avoid simultaneous changes in plugins that independently write shared remote tunnel settings. Existing individual DNS records are sufficient.

References:
- https://developers.cloudflare.com/tunnel/features/locally-managed-tunnels/configuration-file/
- https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/routing-to-tunnel/dns/
- https://developers.cloudflare.com/tunnel/concepts/
- https://github.com/tobychui/zoraxy/issues/930

## 5. Activation and testing

For a remote change, Mesh persists a restart obligation, drains the connector if configured, atomically writes each file, restarts Zoraxy, probes readiness, and resumes the connector. Failure leaves the obligation outstanding for retry. Pending changes are not atomic across multiple files. A local edit made through Zoraxy is assumed already activated on its originating node. Direct local file edits require a local reload. No Zoraxy schema validation beyond JSON syntax is provided. The optional monitor checks one local probe after reconciliation; peer timeouts or local scan errors can delay checks. Pausing Mesh also pauses activation and monitoring.

Acceptance checklist:
1. Create a disposable route in node A's UI, confirm files and runtime behavior on B and C.
2. Disconnect B, create a different route on A, reconnect B and verify convergence.
3. Change the same route on both disconnected nodes, reconnect and confirm the UI flags a conflict without silently replacing either local file.
4. Resolve the conflict in Mesh and confirm remote activation.
5. Delete a disposable route; check every node and confirm an unknown host does not fall through to a private app.
6. Fail the local health probe and confirm cloudflared actually stops on that node; restore the probe and verify connector recovery.
7. Stop one node entirely and test the public hostname through the remaining tunnel replicas.
8. Exercise failures of the drain/restart/resume commands and verify the dashboard and service logs.
9. Test a prolonged partition. Existing rules may remain active or stale on disconnected nodes. This design does not enforce quorum, globally atomic route activation, or immediate revocation of previously replicated content.

Until these checks pass on your actual Zoraxy versions and topology, do not deploy as a production HA ingress.
