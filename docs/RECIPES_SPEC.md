# fab Command Dictionary & Operational Graph Specification (`fab-recipes-v1`)

Status: implemented in `internal/recipes` (since v1.0.0).

## 1. Purpose & Non-Goals

`fab cmd` is a deterministic, OS-aware, tool-aware **command dictionary and operational graph** for network, system, application, security, and Proxmox/edge maintenance.

- **Do not reinvent the wheel**: orchestrate proven, safe standalone tools (`ss`, `lsof`, `dig`, `openssl`, `curl`, `ip`, `nft`, `journalctl`, `systemctl`, `docker`, `rsync`, `proxxx`, `certmate`, `agssh`, `log0`, `def0`, etc.) instead of re-implementing them.
- **Deterministic core, dynamic injection**: ship a curated offline core inside the `fab` binary and allow controlled Airlock injection (`fab airlock --recipes <dir|url>`) plus local overrides (`~/.config/fab/recipes.json`) without recompiling `fab`.
- **Zero shell injection by construction**: commands are modeled as typed `argv` arrays and Go-wired pipelines (`os.Pipe`), never raw `/bin/sh -c` string interpolation.
- **Print-first, fail-closed execution**: default behavior renders the exact command, verifies local tool availability, and shows bound `next` graph edges; execution requires explicit `--exec` (and `--yes` for mutating recipes).

---

## 2. Three-Layer Resolution & Airlock Injection

At load time, `fab` merges three recipe layers in strict precedence order (on a matching `id`, `recipes.json` replaces the other two, and a pack never replaces a recipe of the core):

| Priority | Layer | Location | Trust & Integrity |
|----------|-------|----------|-------------------|
| 1 (base) | Core embedded | `internal/recipes/core.json` | Compiled into `fab` binary, 0 bytes network |
| 2 (dynamic) | Airlock packs | `~/.local/share/fab/knowledge/recipes/*.json` | Synced via `fab airlock --recipes <dir\|url>`, SHA256 recorded in `manifest.json` (unlisted or altered packs are refused at load), no publisher signature, immediate return to `airgap` |
| 3 (override) | Local user overrides | `~/.config/fab/recipes.json` | Confined via `*os.Root`, mode `<= 0600` audited by `fab doctor --audit-env`, never committed |

Validation rules (fail-closed):
- Every file MUST declare `"schema": "fab-recipes-v1"`.
- Duplicate `id` within the same file is rejected (`ERR_REGISTRY_INVALID`).
- A pack with an `id` of the embedded core is refused by `fab airlock --recipes`. If a later `fab` takes an `id` that a synced pack has, the recipe of the core is the one in use.
- An alias of the embedded core always means the recipe with that `id` of the core, or the one that replaces it in `recipes.json`. One of `recipes.json` comes before one of a pack.
- Ids, also those in `next`, domains, aliases and parameter names start with a letter or a digit and have at most 64 letters, digits, dots, dashes and underscores.
- Control and invisible characters are dropped from every text of a pack when it is loaded.
- Every `{param}` referenced in any `argv` / `stages` element MUST be declared in `params`.
- Every `next[].id` edge of the core catalog MUST resolve to a known recipe ID (enforced by `TestCoreCatalogIntegrity`). Edges of other packs are not checked at load.

---

## 3. Schema (`fab-recipes-v1`)

```json
{
  "schema": "fab-recipes-v1",
  "pack": "core",
  "version": "1.0.0",
  "recipes": [
    {
      "id": "net.tls.expiry",
      "domain": "net",
      "title": "Inspect remote TLS certificate chain and expiry",
      "ask": ["quando scade il certificato", "when does the certificate expire"],
      "tags": ["tls", "ssl", "cert", "https", "x509", "expiry"],
      "risk": "ro",
      "network": "required",
      "params": {
        "host": { "type": "host", "required": true, "description": "Target FQDN or IP" },
        "port": { "type": "port", "required": false, "default": "443", "description": "TCP port" }
      },
      "variants": [
        {
          "os": ["darwin", "linux"],
          "requires": ["openssl"],
          "stages": [
            ["openssl", "s_client", "-servername", "{host}", "-connect", "{host}:{port}"],
            ["openssl", "x509", "-noout", "-subject", "-issuer", "-dates"]
          ],
          "stdin": ""
        }
      ],
      "next": [
        { "id": "net.dns.trace", "when": "SNI mismatch or connection refused", "pass": { "host": "{host}" } },
        { "id": "sec.eu.edge", "when": "check full GDPR/headers/TLS posture", "pass": { "host": "{host}" } }
      ]
    }
  ]
}
```

Optional fields for people who ask instead of typing an id:
- `ask` (list of strings): how a person asks for this recipe, in Italian and English. It weighs more than `tags` in the search and is never executed.
- `agent` (object, instead of `variants` and `params`): the tool has no command line, only an MCP server. `server` and `say` (what to ask) are required, `tool` is optional. `fab` shows them and has nothing to run: `rendered_command` is empty, `ready` is `false`, `--exec` is refused with `ERR_USAGE`.
- `exit_1` (string): what exit code 1 of the command means when it is not a failure (`lsof` exits 1 when nothing listens on the port). `fab` prints it next to the exit code, which stays 1.

### 3.1 Typed Parameter Validators (`params`)

All parameter values are validated in Go before rendering or execution. Shell metacharacters are never interpreted because execution uses `exec.Command` directly (no `/bin/sh`).

| Type | Validation Rule |
|------|-----------------|
| `host` | Valid RFC 1123 hostname or `net/netip.ParseAddr`; `<= 253` chars; no whitespace, `/`, or control chars |
| `port` | Base-10 integer `1..65535` |
| `cidr` | Valid `net/netip.ParsePrefix` |
| `pid` | Base-10 integer `1..4194304` |
| `iface` | 1 to 32 letters, digits and `._:-`, not starting with a dash |
| `service` | 1 to 128 letters, digits and `@._:-`, not starting with a dash |
| `path` | Non-empty, no NUL byte (`\x00`), no control chars `< 0x20`, no `name:` before the first slash unless the parameter is `remote` |
| `url` | `http` or `https` address with a host |
| `pattern` | Non-empty, `<= 256` chars, no NUL byte |
| `int` | Base-10 integer within optional `min`/`max` bounds |
| `enum` | Exact match against declared `values[]` allowlist |

Every type refuses a value that would change the command instead of filling it in:

- A value that begins an argument with a dash is an error, because the tool would read an option, unless `--` or `-e` comes right before it. A file is written as `./-name`.
- `jpg:x` is an instruction to some tools and not a file, so a path with a colon before the first slash is an error: `./jpg:x` is the file. A parameter with `"remote": true` takes `host:path` (`app.rsync.dryrun`, `net.copy.remote`).
- The name of a file to write cannot contain `%`, which some tools replace with a number.
- A word or a `key=value` that the recipe has no parameter for is `ERR_USAGE`.

A parameter of type `path` can list the file types it takes in `ext` (`["mp4", "mov"]`). With it, `ferie.mp4` in a question is its value; without it, only a word that starts with `/`, `./` or `../` is. A recipe that only reads other types is not proposed for that file. When a recipe requires two paths with `ext`, `fab` fills them in if the question names two files and either their types say which is which or only a word such as "and" is between them (`unisci a.pdf e b.pdf`); otherwise it fills in neither.

A parameter of type `int` takes a number from the question only when `units` says so (`["px", "pixel", ""]`): the unit is next to the number or glued to it (`800 pixel`, `800px`, `crf 23`). An empty unit also accepts a number after "to" or "a" with no other word after it (`to 800`, not `to 800 KB`). A parameter of type `port` that has a default takes a number only right after "port" or "porta". The numbers of the question that went nowhere are in `unused`, and the text shows them as `not in the command`.

A variant that writes a file declares it in `creates` (`"{out}"`, or `"{out}-*.png"` for many). `--exec` stops with `ERR_USAGE` when that file is already there. Only the `*` of the recipe is a wildcard: one in the value of a parameter is part of the name.

### 3.2 OS-Aware & Tool-Aware Variant Selection

For each recipe, `fab` iterates `variants[]` in order:
1. Skip variants whose `os[]` does not include `runtime.GOOS` (or `"any"`).
2. Check every binary in `requires[]` via `installer.LookBinary(binDir, bin)`.
3. Pick the **first** variant where all required binaries exist (`ready: true`).
4. If no variant has all binaries present, pick the first OS-matching variant with `ready: false` and populate `missing_binaries[]` so the user sees both the exact command and what is missing.

### 3.3 Shell-Free Multi-Stage Pipelines (`stages`)

When a variant has multiple `stages` (e.g., `openssl s_client ... | openssl x509 ...`):
- **Render mode**: prints POSIX-quoted `argv` joined by ` | ` for clean copy/paste.
- **Exec mode (`--exec`)**: spawns each stage directly via `exec.CommandContext` wired with Go `os.Pipe()` (zero `/bin/sh` process, zero command injection, deterministic exit status propagation).

---

## 4. Security & Execution Guardrails

| Mode / Surface | `risk: "ro"` | `risk: "mut"` | `network: "required"` in `airgap` |
|----------------|--------------|---------------|-----------------------------------|
| `fab cmd <id> [k=v...]` (default) | Render only (0 exec) | Render only (0 exec) | Render only (0 network) |
| `fab cmd <id> --exec` | Allowed | **REFUSED** (`ERR_USAGE`: requires `--yes`) | **BLOCKED** (`ERR_AIRGAP_BLOCKED`) |
| `fab cmd <id> --exec --yes` | Allowed | Allowed (respects `--sandbox`/`--jail`) | **BLOCKED** unless `--online` |
| MCP `fab_cmd` | Render only (`exec` disabled by design) | Render only (`exec` disabled by design) | Render only |

Additional invariants:
- `fab --sandbox`, `fab --airgap-strict` and `fab --jail` apply to every stage of `--exec`. `--compact` does not apply to recipes.
- In `airgap`, stages run without network where the platform enforces it (see `CONTRACT.md`, section 4).
- Airlock-injected recipes with `risk: "mut"` are tagged `"source": "airlock"` and require `--yes` on CLI (never auto-executed).
- Graph traversal (`fab cmd --graph <id>`) is cycle-safe (visited set + max depth `4`).

---

## 5. CLI & MCP Interface

- `fab cmd <query>`: ranked offline search across `ask`, `title`, `id`, `tags`, with the host, port, path or record type found in the question already filled in (filterable via `--domain net|sys|app|sec|dev|media|docs|pve`, `--ready-only`).
- `fab cmd <id> [key=value...]`: render exact OS/tool-aware command, parameter bindings, readiness status, and bound `next` graph edges.
- `fab cmd <id> [key=value...] --exec [--yes]`: execute via shell-free `argv`/`os.Pipe` under `fab` posture and isolation flags.
- `fab cmd --graph <id> [key=value...]`: display the operational graph reachable from `<id>` with bound parameters.
- `fab airlock --recipes <dir|url>`: sync of external recipe packs into `~/.local/share/fab/knowledge/recipes/` with SHA256 manifest + immediate return to `airgap`.
- `fab find <query>`: automatically includes matching recipes alongside tools, `repodocs`, `fabgpt-faq`, and `small-worlds`.
- MCP `fab_cmd` (added to `PARITY_MATRIX`, 15th MCP tool): read-only search, render, and graph traversal (never executes).

---

## 6. Core Catalog

This section is checked against `internal/recipes/core.json` by `TestSpecListsTheCoreCatalog`.

### Domain `net`: Networking, DNS, TLS, Routing (16 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `net.port.listen` | List all listening TCP/UDP sockets with owning PID | darwin: `lsof` / linux: `ss` | `ro` | `offline` | `net.port.owner`, `sys.proc.topmem` |
| `net.port.owner` | Show process owning a specific TCP port | darwin: `lsof` / linux: `ss` | `ro` | `offline` | `sys.proc.files`, `net.tls.expiry` |
| `net.tls.expiry` | Inspect remote TLS certificate subject, SANs, and expiry | `openssl`, `awk` | `ro` | `required` | `net.dns.trace`, `sec.eu.edge` |
| `net.dns.trace` | Full iterative DNS resolution trace from root servers | `dig` | `ro` | `required` | `net.dns.records`, `net.tls.expiry` |
| `net.dns.records` | Query DNS records (A, AAAA, MX, TXT, NS, CAA) cleanly | `dig` | `ro` | `required` | `net.dns.trace`, `sec.eu.edge` |
| `net.ip.owner` | Show the network (ASN) and the operator of an IP address (whois, Team Cymru) | `whois` | `ro` | `required` | `net.host.ping` |
| `net.domain.owner` | Show who registered a domain and when it expires (whois) | `whois` | `ro` | `required` | `net.dns.records`, `net.tls.expiry` |
| `net.mail.auth` | Check the SPF and DMARC records of a domain (dig) | `dig`, `awk` | `ro` | `required` | `net.dns.records` |
| `net.cert.issued` | List the certificates issued for a domain and its subdomains, still in force (Cert Spotter) | `curl`, `jq` | `ro` | `required` | `net.tls.expiry` |
| `net.http.timings` | Breakdown DNS, TCP, TLS, TTFB, and total HTTP latency | `curl` | `ro` | `required` | `net.tls.expiry`, `net.dns.trace` |
| `net.route.table` | Inspect local routing table and default gateway | darwin: `netstat` / linux: `ip` | `ro` | `offline` | `net.iface.addrs` |
| `net.iface.addrs` | Show the IP addresses of this machine | darwin: `ifconfig`, `awk` / linux: `ip` | `ro` | `offline` | `net.route.table` |
| `net.copy.remote` | Copy a folder to another machine over SSH (rsync) | `rsync` | `mut` | `required` | `app.rsync.dryrun` |
| `net.file.download` | Download a file from a URL into this folder (curl) | `curl` | `mut` | `required` | `sec.file.hash` |
| `net.host.scan` | Find the open ports and services of another machine (nmap) | `nmap` | `ro` | `required` | `net.host.ping` |
| `net.host.ping` | Check whether a machine answers (ping) | `ping` | `ro` | `required` | `net.host.scan` |

### Domain `sys`: OS, Storage, Memory, Processes, Services (12 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `sys.disk.usage` | Filesystem disk usage (human-readable) | `df` | `ro` | `offline` | `sys.disk.top` |
| `sys.disk.top` | Largest directories under a target path | `du`, `sort`, `head` | `ro` | `offline` | `sys.disk.usage` |
| `sys.mem.pressure` | Live memory and swap pressure snapshot | darwin: `vm_stat` / linux: `free` | `ro` | `offline` | `sys.proc.topmem` |
| `sys.proc.topmem` | Top 15 processes by resident memory (RSS) | `ps`, `head` | `ro` | `offline` | `sys.proc.files`, `sys.mem.pressure` |
| `sys.proc.topcpu` | Top 15 processes by CPU usage | `ps`, `head` | `ro` | `offline` | `sys.proc.files` |
| `sys.proc.files` | Open files and network sockets for a specific PID | `lsof` | `ro` | `offline` | `net.port.listen` |
| `sys.svc.failed` | List failed systemd units (Linux) or launchd jobs (macOS) | linux: `systemctl` / darwin: `launchctl`, `awk` | `ro` | `offline` | `sys.svc.logs` |
| `sys.svc.logs` | Last N error/warning log lines for a service | linux: `journalctl` / darwin: `log` | `ro` | `offline` | `sys.svc.failed` |
| `sys.file.find` | Find a file by its name (find) | `find` | `ro` | `offline` | `sys.file.grep` |
| `sys.file.grep` | Find the files that contain a text (grep) | `grep` | `ro` | `offline` | `sys.file.find` |
| `sys.file.archive` | Pack a folder into a compressed archive (tar) | `tar` | `mut` | `offline` | `net.copy.remote` |
| `sys.apps.outdated` | List the installed programs that have an update (brew) | darwin: `brew` / linux: `apt` | `ro` | `required` | - |

### Domain `app`: Containers, Logs, Git, Files, Models (8 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `app.docker.ps` | Compact Docker container status, image, and port mappings | `docker` | `ro` | `offline` | `app.docker.logs`, `app.docker.stats` |
| `app.docker.logs` | Tail last N log lines of a Docker container | `docker` | `ro` | `offline` | `app.docker.ps` |
| `app.docker.stats` | One-shot CPU, memory, and I/O snapshot of running containers | `docker` | `ro` | `offline` | `sys.mem.pressure` |
| `app.logs.inspect` | Last 50 error and warning lines of a log file | `grep`, `tail` | `ro` | `offline` | `sys.svc.logs` |
| `app.git.large` | Inspect git repository object counts and pack disk size | `git` | `ro` | `offline` | `sec.repo.gate` |
| `app.rsync.dryrun` | Safe dry-run rsync diff preview between two local paths | `rsync` | `ro` | `offline` | `sys.disk.usage` |
| `app.lmget.list` | Inspect local verified open models managed by lmget | `lmget` | `ro` | `offline` | `sys.disk.usage` |
| `app.hf.download` | Download a model or a dataset from Hugging Face (hf) | `hf` | `mut` | `required` | `app.lmget.list` |

### Domain `sec`: Security, Hardening, Compliance, Supply Chain (13 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `sec.repo.gate` | Run deterministic fab gate on a target repository | `fab` | `ro` | `offline` | `sec.def0.scan` |
| `sec.def0.scan` | Deterministic supply-chain and Trojan Source scan via def0 | `def0` | `ro` | `offline` | `sec.repo.gate` |
| `sec.eu.edge` | EU privacy, headers, and TLS compliance check via fab eu-check | `fab` | `ro` | `required` | `net.tls.expiry`, `net.dns.records` |
| `sec.agssh.check` | Security headers, CSP and third-party egress of a live site via agssh | `agssh` | `ro` | `required` | `sec.privacy.scan`, `sec.eu.edge` |
| `sec.privacy.scan` | EU privacy compliance audit (GDPR / ePrivacy / AI Act) via scanprivacy | `scanprivacy` | `ro` | `required` | `sec.eu.edge`, `sec.agssh.check` |
| `sec.graph.check` | Check code architecture cycles and hotspots via l0-graph | `l0-graph` | `ro` | `offline` | `sec.repo.gate` |
| `sec.secrets.scan` | Find passwords and keys in the history of a repository (gitleaks) | `gitleaks` | `ro` | `offline` | `sec.repo.gate` |
| `sec.deps.vulns` | Find known vulnerabilities in the dependencies of a project (osv-scanner) | `osv-scanner` | `ro` | `required` | `sec.def0.scan` |
| `sec.file.hash` | Compute the SHA-256 of a file (shasum) | darwin: `shasum` / linux: `sha256sum` | `ro` | `offline` | - |
| `sec.cert.file` | Read a certificate file: names, issuer and dates (openssl) | `openssl`, `awk` | `ro` | `offline` | `net.tls.expiry` |
| `sec.cert.csr` | Create a certificate request (CSR) and its private key, without a password (openssl) | `openssl` | `mut` | `offline` | `sec.cert.match` |
| `sec.cert.match` | Check that a private key and a certificate go together (openssl) | `openssl`, `awk` | `ro` | `offline` | `sec.cert.file` |
| `sec.cert.pem` | Convert a binary certificate (DER) to PEM (openssl) | `openssl` | `mut` | `offline` | `sec.cert.file` |

### Domain `pve`: Proxmox VE / PBS & Sovereign Edge (4 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `pve.cockpit` | Launch interactive Proxmox VE & PBS TUI cockpit via proxxx | `proxxx` | `ro` | `optional` | `pve.nodes.status` |
| `pve.nodes.status` | Non-interactive Proxmox cluster node status via proxxx | `proxxx` | `ro` | `optional` | `pve.cockpit`, `net.port.listen` |
| `pve.cert.status` | Inspect managed TLS certificate inventory via certmate | `certmate` | `ro` | `optional` | `net.tls.expiry` |
| `pve.cf.drift` | What of a Cloudflare zone snapshot migrates by itself (AUTO/ASK/MANUAL) via flareover | `flareover` | `ro` | `offline` | `net.dns.records` |

### Domain `media`: Video, Audio, Images, Voice (9 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `media.video.compress` | Make a video file smaller (ffmpeg, H.264) | `ffmpeg` | `mut` | `offline` | `media.video.info` |
| `media.video.info` | Show codec, resolution and duration of a video (ffprobe) | `ffprobe` | `ro` | `offline` | `media.video.compress` |
| `media.audio.extract` | Extract the audio track of a video to MP3 (ffmpeg) | `ffmpeg` | `mut` | `offline` | `media.video.info` |
| `media.image.resize` | Shrink an image to fit a size in pixels (magick) | `magick` | `mut` | `offline` | `media.image.convert` |
| `media.image.convert` | Convert an image to another format (magick) | `magick` | `mut` | `offline` | `media.image.resize` |
| `media.meta.show` | Show the metadata of a photo or a file (exiftool) | `exiftool` | `ro` | `offline` | `media.meta.strip` |
| `media.meta.strip` | Remove the metadata of a photo, keeping a copy of the original (exiftool) | `exiftool` | `mut` | `offline` | `media.meta.show` |
| `media.image.favicon` | Make a favicon.ico from an image (magick) | `magick` | `mut` | `offline` | `media.image.convert` |
| `media.text.speak` | Read a text file aloud (say) | darwin: `say` / linux: `espeak-ng` | `ro` | `offline` | - |

### Domain `docs`: PDF and Markdown Documents (7 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `docs.pdf.text` | Extract the text of a PDF (pdftotext) | `pdftotext` | `ro` | `offline` | `docs.pdf.ocr` |
| `docs.pdf.info` | Show pages, author and dates of a PDF (pdfinfo) | `pdfinfo` | `ro` | `offline` | `docs.pdf.text` |
| `docs.pdf.images` | Turn the pages of a PDF into PNG images (pdftoppm) | `pdftoppm` | `mut` | `offline` | `docs.pdf.info` |
| `docs.pdf.ocr` | Make a scanned PDF searchable with OCR (ocrmypdf) | `ocrmypdf` | `mut` | `offline` | `docs.pdf.text` |
| `docs.pdf.merge` | Merge two PDF files into one (pdfunite) | `pdfunite` | `mut` | `offline` | `docs.pdf.info` |
| `docs.md.pdf` | Convert a Markdown file to PDF (pandoc, typst) | `pandoc`, `typst` | `mut` | `offline` | `docs.md.docx` |
| `docs.md.docx` | Convert a Markdown file to a Word document (pandoc) | `pandoc` | `mut` | `offline` | `docs.md.pdf` |

### Domain `dev`: Scripts, Data Files, Forges (9 recipes)

| ID | Purpose | OS / Required Tools | Risk | Net | Graph `next` |
|----|---------|---------------------|------|-----|--------------|
| `dev.shell.lint` | Find the mistakes in a shell script (shellcheck) | `shellcheck` | `ro` | `offline` | - |
| `dev.actions.lint` | Check the GitHub Actions workflows of this repository (actionlint) | `actionlint` | `ro` | `offline` | `dev.ci.runs` |
| `dev.json.check` | Check and pretty-print a JSON file (jq) | `jq` | `ro` | `offline` | - |
| `dev.sqlite.tables` | List the tables of a SQLite database (sqlite3) | `sqlite3` | `ro` | `offline` | - |
| `dev.pr.open` | List the open pull requests on your GitHub repositories (gh) | `gh` | `ro` | `required` | `dev.ci.runs` |
| `dev.ci.runs` | Show the latest GitHub Actions runs of this repository (gh run) | `gh` | `ro` | `required` | `dev.actions.lint` |
| `dev.issue.open` | List the open issues of this repository (gh issue) | `gh` | `ro` | `required` | `dev.pr.open` |
| `dev.mr.open` | List the open merge requests of this repository (glab) | `glab` | `ro` | `required` | - |
| `dev.git.search` | Find the commits that added or removed a text (git log -S) | `git` | `ro` | `offline` | `sys.file.grep` |
