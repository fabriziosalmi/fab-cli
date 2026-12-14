# Security Policy

## Reporting a Vulnerability

If you discover a security vulnerability in `fab-cli` (such as an airgap bypass, signature verification bypass, path traversal outside `*os.Root`, command injection in `fab cmd`, or privilege/sandbox escape), please report it privately, through [GitHub private vulnerability reporting](https://github.com/fabriziosalmi/fab-cli/security/advisories/new). If that page is not available, open an issue that only asks for a private contact, without details.

Include the version (`fab --version`), the system, what an attacker can do, and the steps to reproduce it. Fixes are made on the latest version.

## Security Invariants

`fab-cli` enforces the following fail-closed guarantees:
1. **Airgap by default**: without `--online` or `FAB_ONLINE=1`, `fab` makes no network request and, on macOS, the kernel denies outbound connections to the processes it starts. On Linux this second part is not enforced, and `fab posture` says so. Exceptions are listed in [CONTRACT.md](CONTRACT.md#4-network-posture-contract).
2. **Fail-closed artifact integrity**: binary installs require verified SHA256 digests and optional Ed25519 signatures; local verification (`fab verify`) is 100% offline.
3. **Confined filesystem reads**: local config, registry, lockfile, contexts, and `--file` inputs use Go `*os.Root`.
4. **Metadata-only secret audits**: `fab doctor --audit-env` uses `os.Lstat` exclusively and never opens or reads secret file contents.
5. **Shell-free recipe execution**: `fab cmd --exec` invokes typed `argv` arrays and Go `os.Pipe()` without `/bin/sh`.
6. **Zero external Go dependencies**: stdlib-only (`go 1.25+`) to minimize supply-chain surface.
