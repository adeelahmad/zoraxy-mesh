# v0.3.0-alpha

- Opt-in exact-file plugin configuration scopes, including credentials where explicitly selected.
- Optional per-scope trusted peer fingerprints; enforced for sending and receiving.
- Avoid redundant writes of unchanged state to reduce flash wear.
- Stripped static ARM64 and other release binaries, with build size reported in CI.
- No DNS automation or external synchronization dependencies.

Experimental: actual router, native plugin reload, and Cloudflare replica integration remain untested. State is plaintext at rest with private filesystem permissions.