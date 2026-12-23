# Configuration

The server reads `server.yml`, optional drop-in files from `server.d/`, and protected `secrets.yml` from its configuration directory. Defaults are built in; a fresh installation does not need a hand-written 1000-line configuration. Use the server's `--help` output for directory flags and the generated configuration for the values initialized on that host.

## Sources and precedence

Configuration is merged in this order: built-in defaults, `server.yml`, `server.d/` files in byte-wise filename order, and `secrets.yml`. Command-line flags and runtime environment overrides have higher priority. Maps merge recursively; later scalar values and lists replace earlier values. Invalid values fall back to their documented defaults with a warning rather than preventing startup. Configuration files must be `0600` and `server.d/` must be `0700`; startup fixes incorrect modes and exits with status `78` if an unsafe path cannot be made private. Do not commit configuration or secret files or include their contents in logs or support messages.

Use `server.d/` for optional override files. Project help and report-form settings belong in `server.d/pages.yml`; only regular `.yml` and `.yaml` files are loaded. Secrets belong in `secrets.yml`, not in README examples or source control. The former `yaml.d/` directory is renamed to `server.d/` at startup when possible; if both exist, only `server.d/` is used and the server warns once. If a read-only config directory prevents the rename, the server reads `yaml.d/` as the drop-in directory and warns once. A legacy `server.yaml` is renamed to `server.yml` at startup when possible.

The server never splits or reshuffles ordinary settings between files. When it changes a setting, it updates the file that supplies the effective value; built-in defaults go to `server.yml`, while credentials go to `secrets.yml`. The update preserves other keys, their order and comments, and replaces the file atomically with mode `0600`. The server never creates files in `server.d/`.

## Configuration areas

| YAML area | Purpose |
|------------|---------|
| `server.address`, `server.port`, `server.fqdn`, `server.api_version`, `server.baseurl` | Listener, public host, API version, and base URL resolution |
| `server.pid`, `server.daemonize` | Startup lifecycle; PID files default on and are skipped in application containers and on Windows |
| `server.mode`, `branding` | Runtime mode and application identity |
| `config.dir`, `data.dir`, `cache.dir`, `log.dir`, `backup.dir` | Application directories; flags and environment variables take priority |
| `limit` | HTTP request body and connection timeouts |
| `compression` | Gzip and Brotli response compression, level, and MIME types |
| `db`, `cache` | Database and optional cache connections |
| `debug` | Explicitly enabled diagnostics, profiling, and verbose request/query/cache logging |
| `ssl` | TLS and certificate automation |
| `proxy` | Peers allowed to supply trusted reverse-proxy headers, with automatic or pinned client-IP header selection |
| `limit`, `healthz` | Request limits and health aliases |
| `security`, `server.token` | Security controls and operator credential |
| `token` | Anonymous owner-token limits and lifecycle settings |
| `log` | Access, application, audit, and security logging |
| `scheduler`, `backup`, `restore`, `update` | Scheduled tasks, encrypted backups, restore size limits, retention, and release channel |
| `maintenance` | Automatic recovery pacing, disk cleanup thresholds, and transition notifications |
| `notify`, `contact`, `privacy`, `web.csrf` | Email delivery and contact/privacy protections |
| `page` | Project-defined page/help content settings |
| `i18n` | Default interface language and the enabled locale set |
| `metrics`, `geoip`, `tor`, `i2p` | Metrics, local GeoIP data, and Tor/I2P overlay services |
| `compliance`, `tracking` | Compliance-driven defaults and privacy choices |
| `web.announcements` | Scheduled public site banners and visitor dismissal controls |
| `web.robots`, `web.llms`, `web.security`, `web.cors`, `web.hsts`, `web.csp`, `web.headers`, `web.reports` | Public discovery documents, security metadata, browser headers, and reporting endpoints |
| `web.ui` | Public interface theme and branding assets |
| `output.color`, `output.emoji` | CLI output preferences |
| `cli.binary_download` | Operator-provisioned CLI download directory and authentication policy |
| `data.security_dir`, `data.cve`, `data.trivy` | External security-database storage, NVD CVE API updates, and optional Trivy OCI data |

Configuration is validated per setting. Consult the matching sections of `AI.md` for field-specific accepted values, defaults, and interactions; this table names the complete configuration areas, not a substitute for those detailed constraints.

`server.pid: false` disables the server's own PID-file check and creation. Containers and Windows skip PID files regardless of this setting; Windows service state comes from the Service Control Manager. A service manager that needs its own PID file must use a separate path from the server PID file. Changing `server.pid` or `server.daemonize` takes effect on the next start.

`proxy.client_ip_header` defaults to `auto`, which selects the first present supported client-IP header (`X-Forwarded-For`, `Forwarded`, `CF-Connecting-IP`, `True-Client-IP`, `X-Real-IP`, or `X-Client-IP`). Pin it to one of those headers when the trusted front proxy uses a known header; unsupported values fall back to `auto` with a warning.

`cache.type` defaults to `memory`; `none` disables value caching, while `valkey` and `redis` provide shared TTL storage. Startup and hourly refresh warm only derived blocklist state (1 hour) and GeoIP database availability metadata (7 days), never operator configuration or GeoIP records. In-process TTL values are capped at 10,000 entries and 64 MiB. Rate-limit counters remain database-backed unless an external cache is configured.

The operator mailbox `contact.admin.email` has no generated default. Set it to the real operator address; when it is empty, startup logs a warning and operator email notifications are disabled. Other contact-role addresses remain independent.

## Response compression

Gzip and Brotli compression are enabled by default at level 5 for HTML, CSS, JavaScript, JSON, and XML responses. The server selects a coding accepted by the request, honors `Accept-Encoding` quality weights, and adds `Vary: Accept-Encoding` to identity responses. `level` must be between 1 and 9; invalid levels or MIME lists use the built-in defaults with a warning.

```yaml
compression:
  enabled: true
  level: 5
  types:
    - text/html
    - text/css
    - text/javascript
    - application/json
    - application/xml
```

## Maintenance recovery

An unreachable remote database switches to the local SQLite mirror in degraded mode when a completed mirror is available. Reads and writes continue locally, and writes are journaled for replay when the remote returns. During recovery's full mirror sync, mutating requests receive HTTP 503 with `Retry-After: 5` and `details.reason: database_sync`. If no usable mirror exists, the server enters read-only maintenance mode. Other conditions that can trigger maintenance include a critical database write failure, a configuration write failure, or inability to write to configuration, data, log, or backup directories. Backup and restore file writes also trigger maintenance for disk-full, permission, quota, or read-only filesystem failures; validation and encryption errors stay isolated to that backup operation. Health routes remain available and report the reason, recovery attempts, and next retry; write requests receive HTTP 503 with `Retry-After` and maintenance headers. Recovery retries every 30 seconds by default, with `maintenance.self_healing.max_attempts: 0` meaning unlimited retries. Disk pressure triggers cleanup using the log-retention and backup-retention policies. See the matching `maintenance` values in the generated configuration.

## Consent and announcements

The first-visit consent banner is rendered by the server on every frontend page. On regular pages its Accept and Decline forms work without JavaScript and store the choice in the browser's `cookie_consent` cookie. On `/server/preferences`, the banner links to the granular controls in that page's single form and adds no separate forms. The configured policy link defaults to `/server/privacy`; `position` accepts `top` or `bottom`.

Compliance standards under `compliance` are independent and default to `false`. Enabling any standard requires an encrypted backup password and applies the longest configured minimum audit-log retention: 1 year for GDPR, CCPA, SOC 2, or PCI DSS; 6 years for HIPAA; and 3 years for ISO 27001. Use `api --maintenance compliance report` to review effective settings, or `api --maintenance data export|delete --owner <prefix>` to manage one anonymous owner's data.

Analytics is opt-in. A valid `tracking` provider is rendered only after the visitor enables analytics in the consent controls; the generated same-origin `/server/tracking.js` is also consent-gated and sent with `Cache-Control: no-cache`. Analytics tags and scripts are suppressed on Tor and I2P requests. Supported providers are Google Analytics, Matomo/Piwik, Open Web Analytics, Fathom, Plausible, Umami, Simple Analytics, and Cloudflare Web Analytics. Self-hosted providers use `tracking.url`; the provider host is added to CSP only while tracking is active.

Announcements are rendered before the page header from `web.announcements`. Only enabled messages with a supported type and an active RFC 3339 start/end window are shown. Dismissible messages store their IDs in the `dismissed_announcements` cookie, and Reset on the preferences page clears it.

```yaml
web:
  announcements:
    enabled: true
    messages:
      - id: scheduled-maintenance-2026
        type: warning
        title: Scheduled maintenance
        message: Service may be unavailable during the maintenance window.
        start: "2026-12-01T02:00:00Z"
        end: "2026-12-01T04:00:00Z"
        dismissible: true
```

## TLS and Let's Encrypt

The server supports HTTP-01, TLS-ALPN-01, and DNS-01 ACME challenges. HTTP-01 is answered by the server's HTTP listener and TLS-ALPN-01 by its HTTPS listener; the server does not open separate challenge listeners. Managed Let's Encrypt certificates renew when 30 days or fewer remain; this window is fixed. Use DNS-01 when those public ports are unavailable or a wildcard certificate is needed.

DNS-01 uses the provider name and environment-variable credential names defined by lego. All lego DNS providers are available; no provider allowlist is configured. Store credentials as one flat map under `ssl.letsencrypt.dns_credentials` in `secrets.yml`. Values may be entered as plaintext and are rewritten atomically as AES-256-GCM `enc:v1:` values using `security.encryption_key`; credentials are decrypted only in memory, never logged, and shown masked in configuration views. Provider construction is checked at startup and before each certificate request. A provider or credential error fails that DNS-01 request and is logged without trying another ACME challenge. See [lego's DNS provider documentation](https://go-acme.github.io/lego/dns/) for the provider's exact environment-variable names.

```yaml
ssl:
  letsencrypt:
    enabled: true
    email: operator@example.com
    challenge: dns-01
    dns_provider: cloudflare
    dns_credentials:
      CF_DNS_API_TOKEN: "replace-with-provider-token"
```

For RFC 2136, select `rfc2136` (also `dnsupdate`) and provide `DNSUPDATE_NAMESERVER`; the older `RFC2136_*` variable spelling is accepted. TSIG and GSS-TSIG credential values receive the same encryption and redaction handling. You can set `DNSUPDATE_TSIG_FILE` to a `tsig-keygen` BIND key file or certbot `dns-rfc2136` credentials file. An absolute path is used directly; a relative path is resolved under `{config_dir}/ssl/`. System startup reads the file while still root; user-mode startup reads it as the service user. The server imports supported SHA TSIG keys and saves the key, secret and algorithm through the normal encrypted settings writer. Certbot server and port fill `DNSUPDATE_NAMESERVER` only when it is empty. The key file must be regular, is never changed, and should be owner-only readable; group or other read access produces a warning. A missing or invalid file logs one sanitized error and startup continues with the configured credentials. File edits take effect at the next restart.

## External security data

Security databases are downloaded outside the binary under `data.security_dir` (default: the data directory's `security/` subdirectory). The `cve_update` task uses the NVD CVE 2.0 API, stores its CVE objects in `cve/nvd.json`, and requests only modifications since the last successful update after the initial full download. `data.cve.api_key` is optional and is stored in `secrets.yml`; without a key, updates follow NVD's lower request rate. Trivy data is disabled by default and can be enabled with `data.trivy.enabled`; `data.trivy.source` selects its OCI image reference. The OCI database layer is extracted into `trivy/` only when its metadata `NextUpdate` has passed.

The built-in `firehol_level1` IPv4 list is always included when blocklists are enabled. Operators may add HTTPS-only IP or domain sources; there is no built-in domain feed. Validated lists are stored under `security/blocklists/`, reloaded after updates, and stale checks are visible through health endpoints.

```yaml
data:
  cve:
    source: https://services.nvd.nist.gov/rest/json/cves/2.0
    filter_by_cpe: false
    api_key: ""
  trivy:
    enabled: false
    source: ghcr.io/aquasecurity/trivy-db:2
security:
  blocklists:
    enabled: true
    extra_sources: []
```

## Local mirror for remote databases

`db.cache` configures the local SQLite mirror used with remote libSQL/Turso, PostgreSQL, MySQL/MariaDB, and SQL Server databases. It is always enabled for remote drivers; `enabled` and `offline_mode` are removed legacy keys. Reads check the mirror first, remote writes update it, and background synchronization keeps it fresh. During an outage, reads and writes continue through the mirror; writes are journaled and replayed when the remote returns. A full sync then reconciles the mirror before normal remote operation resumes. SQLite as the primary database does not use a separate mirror. See AI.md PART 8, “Local SQLite Mirror,” for recovery and conflict behavior.

```yaml
db:
  cache:
    path: "${DATA_DIR}/db/cache.db"
    sync_interval: 30s
    max_age: 1h
```

These settings tune the mirror path and freshness; the mirror itself remains enabled automatically for remote database drivers.

## Debug diagnostics

Debug endpoints and detailed diagnostics require the explicit `--debug` flag or `DEBUG=true`. The selected `debug` mode enables the debug flag by default, while an explicit `--debug=false` or `DEBUG=false` keeps the endpoints off. They exist only under root `/debug/*`; there are no `/api/debug/*` or versioned debug aliases. Every `/debug/*` route also requires `Authorization: Bearer <server.token>`; the debug flag never bypasses authentication.

```yaml
debug:
  pprof: true
  log_queries: true
  log_cache: true
  log_bodies: false
  max_body_log_size: 10KB
  block_profile_rate: 1
  mutex_profile_fraction: 1
  runtime_endpoints: true
```

`pprof` controls `/debug/pprof/*`. `runtime_endpoints` controls `/debug/vars`, `/debug/config`, `/debug/routes`, `/debug/cache`, `/debug/db`, `/debug/scheduler`, `/debug/memory`, `/debug/goroutines`, and `/debug/error500`. Request-body logging is off by default; enabled body previews are bounded and credential fields are redacted. Non-JSON body content is omitted from previews.

## Branding and page content

Branding and public-page extensions belong in `{config_dir}/server.d/branding.yml`. The server sanitizes every configured fragment before rendering it. `header` and `footer` accept HTML only; `about`, `privacy`, and `terms` accept Markdown, HTML, or plain text. Language maps use the request language, then `default`. Oversized or invalid entries are ignored and the built-in content is used. `privacy.retention.period` accepts one string for all languages or a language map with an optional `default` value; an empty or unset value uses the translated built-in statement.

```yaml
branding:
  content:
    header:
      format: html
      body: '<p>Example organization</p>'
    about:
      format: md
      body:
        default: 'Maintained by the Example team.'
        it: 'Gestito dal team Example.'
    footer:
      format: html
      body: '<p>Powered by <strong>Example</strong></p>'
```

`header` is appended inside the public header, `about` and `privacy` extend their built-in pages, `terms` replaces the built-in terms, and `footer` replaces the optional branding block above the standard footer. Scripts, forms, frames, unsafe URLs, and links to `/server/contact` are removed. The terms API returns the configured source text and its format.

The same `branding.yml` file accepts `server.seo` metadata. Robots directives default to `index,follow` only for registered public pages; internal and management routes default to `noindex,nofollow`. Verification codes are validated before the server renders their tags. The sitemap and feeds are always available.

```yaml
seo:
  keywords: [api, developer tools]
  author: Example Organization
  og_image: https://example.org/social-card.png
  twitter_handle: '@example'
  title_separator: ' - '
  canonical: ''
  noindex: false
  opengraph:
    enabled: true
    type: website
    site_name: ''
  twitter:
    enabled: true
    card: summary_large_image
    creator: ''
  sitemap:
    max_urls: 50000
    include_images: false
  feed:
    max_items: 50
    title: ''
```

## Contact destinations and webhooks

Contact destinations include `admin`, `security`, `abuse`, `general`, and `dpo`. The `admin` destination is the internal notification recipient; the other roles serve their documented public or submission workflows. Supported recipient roles accept named webhook URLs; DPO additionally accepts a `name`. Empty role destinations follow the fallback rules in AI.md PART 12; the admin address is never exposed publicly.

Declared webhook transport names are `telegram`, `discord`, `slack`, `mattermost`, `pushover`, `gotify`, and `generic`. A project-specific adapter must be named in IDEA.md, registered in `src/notify/`, and added to the configuration allowlist in `src/config/schema.go`; undeclared names are ignored with one warning. URLs and generated per-webhook signing secrets are sensitive and belong in `secrets.yml`; never publish them in ordinary config examples.

```yaml
contact:
  admin:
    email: operator@example.com
    webhooks:
      generic: "https://hooks.example.net/replace-me"
  security:
    email: security@example.com
```

## Restore limits

`restore` bounds backup restore and import work. Archive size, total expanded size, and single-file size accept byte counts with `K`, `M`, or `G` suffixes (or `KB`/`KiB`, `MB`/`MiB`, `GB`/`GiB`). Invalid settings fall back to the documented defaults with a startup warning.

```yaml
restore:
  max_archive_size: 1G
  max_expanded_size: 4G
  max_files: 10000
  max_file_size: 512M
  max_ratio: 100
```

The defaults cap compressed archives at 1 GiB, expanded content at 4 GiB, files at 10,000 total and 512 MiB each, and the expanded-to-compressed ratio at 100:1. Restored files use safe permissions; symlinks, special files, unsafe paths, and unsafe mode bits are rejected.

## Languages

`i18n.default_language` sets the language used when a workflow has no request language, such as operator notifications. `i18n.available_languages` controls which embedded locales visitors can select and receive through language negotiation.

By default, every embedded locale is enabled. Operators may disable optional locales, but the required English, Spanish, French, German, Italian, and Arabic locales are always enabled. Unsupported codes are ignored with a startup warning, and missing required codes are restored with a warning.

```yaml
i18n:
  default_language: en
  available_languages: [en, es, fr, de, it, ar, zh, ja]
```

## I2P eepsite

I2P is disabled by default outside containers and enabled by default inside the application container. `i2p` controls the private eepsite lifecycle; an installed `i2pd` is preferred, while an operator-provided SAM bridge is used when no local binary is available. If neither provider is available, the server continues without opening the I2P backend listener. Public autodiscovery includes the `.b32.i2p` address only when the service is active and `expose` is enabled.

```yaml
i2p:
  enabled: false
  expose: false
  binary: ""
  sam_address: 127.0.0.1:7656
  virtual_port: 80
  inbound_length: 3
  outbound_length: 3
  inbound_quantity: 5
  outbound_quantity: 5
  signature_type: 7
  bootstrap_timeout: 300
```

The server creates and protects the I2P destination key under `{data_dir}/i2p/site/site-keys.dat`. Do not copy, publish, or edit that key. `--i2p` enables the service for the current run; `I2P_ENABLED` provides the environment override. The status command and `/server/i2p/status` report lifecycle state without exposing private key material.

## Secrets and credentials

`server.token`, database/cache credentials, SMTP credentials, private keys, installation secrets, encryption keys, and backup passwords are sensitive. Store them in the protected config or secrets files generated for the server. Do not pass passwords on command lines. Configuration and backup passwords use Argon2id; API tokens are stored as SHA-256 hashes. The server redacts secret values from logs and operator-facing config output.

Generated secrets are stored in `secrets.yml` or in the database secret store according to the key's lifecycle. Secret rotation is performed through the documented maintenance commands, not by copying secret values into ordinary configuration examples.

## Environment variables

The server reads the runtime and directory variables below. Database/cache connection variables and initialization variables are described separately because they seed configuration only on first run.

| Variable | Purpose |
|----------|---------|
| `NO_COLOR` | Disable ANSI color output when set to a non-empty value |
| `TERM` | Detect terminal capabilities; `dumb` disables ANSI output |
| `DOMAIN` | Highest-priority public hostname override |
| `PORT` | Listen port override checked at every startup; `--port` takes precedence |
| `LISTEN` | Listen address override checked at every startup; `--address` takes precedence |
| `HOSTNAME` | Hostname candidate after `os.Hostname()` during public URL resolution |
| `MODE` | Select `production` (default) or `development`; aliases are documented in the CLI help |
| `DEBUG` | Enable debug behavior when set to a truthy value; `--debug` takes precedence |
| `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD` | SMTP connection overrides |
| `SMTP_FROM_NAME`, `SMTP_FROM_EMAIL`, `SMTP_TLS` | SMTP sender and TLS mode overrides |
| `CONFIG_DIR`, `DATA_DIR`, `LOG_DIR`, `DATABASE_DIR`, `BACKUP_DIR`, `CACHE_DIR` | Directory overrides applied at every startup where supported |
| `I2P_ENABLED` | Override `i2p.enabled` for this process |
| `LC_ALL`, `LANG` | Select the CLI language when no explicit language flag or CLI config value is set |
| `API_TOKEN` | Client token fallback, after `--token` and before `cli.yml` |

Directory variables are applied on every startup; command-line directory flags take precedence over them. The following values initialize configuration only on the first run.

| Variable | Purpose |
|----------|---------|
| `APPLICATION_NAME` | Initial application title |
| `APPLICATION_TAGLINE` | Initial application description |
| `DB_TYPE` | Initial driver when `DATABASE_URL` is not set: `sqlite`, `libsql`, `postgres`, `mysql`/`mariadb`, or `mssql` (aliases are documented below) |
| `DATABASE_DRIVER` | Deprecated alias for `DB_TYPE`; `DB_TYPE` takes precedence when both differ |
| `DB_HOST`, `DB_PORT`, `DB_NAME`, `DB_USER`, `DB_PASSWORD`, `DB_TOKEN` | Initial separate database settings when `DATABASE_URL` is not set; credentials are saved to `secrets.yml` |
| `DATABASE_URL` | First-run database connection string; saved to `secrets.yml` when it contains credentials, otherwise `server.yml` |
| `CACHE_URL` | First-run Valkey/Redis connection string; saved to `secrets.yml` when it contains credentials, otherwise `server.yml` |

First-run-only values are written to configuration and ignored on later starts. Credential-bearing connection strings are stored in the protected secrets file. Do not use an environment variable as a substitute for rotating an already-persisted secret.

## Security and public endpoints

`web.security` configures the RFC 9116 repository report URL, expiry, disclosure policy, and whether the project PGP public key is advertised. The secondary security contact is configured under `contact.security`; security-report storage/encryption settings are under `security`. The root-owned well-known namespace serves the implemented security, LLM-discovery, PGP-key, Web Key Directory, and active ACME challenge entries. Web Key Directory is available only when a valid published security key exists and the security contact mailbox domain matches the request host; unknown paths return `404`. Reverse-proxy-derived URLs and origins are trusted only when the immediate peer is allowed by `proxy`.

See [Security](security.md) for the public reporting endpoints and [Integrations](integrations.md) for discovery settings.

`notify.disk_low` controls the scheduled disk-space warning. It defaults to enabled, an 85% used threshold, a five-minute check interval, and a 24-hour repeat interval. The check deduplicates the data, log, and backup paths by filesystem and emails on a threshold crossing or after the repeat interval when SMTP is configured. Its `notify.email.events.disk_low` toggle defaults to enabled.

`notify.database_error` controls database connection alerts. For local databases, the scheduled probe runs every minute by default and alerts after three consecutive failures; repeated alerts are limited to once per 24 hours while failures continue. A remote outage switches to the mirror immediately and sends the `database_error` alert at that switch. Recovery notification is sent only after journal replay and the full mirror sync complete. Error text has credentials removed. The `notify.email.events.database_error` toggle defaults to enabled and controls both the `database_error` and `database_recovered` emails. The example settings are:

```yaml
notify:
  database_error:
    enabled: true
    failures: 3
    check_interval: 1m
    repeat: 24h
```

## Configuration management

The configuration is file-based; the watcher monitors `server.yml`, `server.d/`, `secrets.yml`, and the configured assets directory and re-merges changes. Restart the service only when an affected feature requires it. Run `api --maintenance config show` to print the effective dotted settings and the layer that supplied each value; secrets are masked, and credential-bearing database or cache URLs retain their non-secret connection details with credentials masked. The command is read-only and does not require operator authentication. Sensitive operations such as secret rotation and backup restoration use the CLI maintenance flow and audit logging. The CLI uses its own configuration file and options; see [CLI reference](cli.md).

## Server self-update

`update.branch` accepts `stable`, `beta`, or `devel`; `daily`, `rolling`, `dev`, and `development` normalize to `devel`. The scheduled `update_check` task runs daily at 06:00. By default it only notifies operators; `auto_install: true` stages updates only when the server was started elevated. `defer_days` is limited to 0–365 and applies to scheduled stable/beta checks; devel ignores it. Manual `--update check` and `--update yes` bypass the defer window.

Use `api --update [check|yes|branch stable|beta|devel]`; the default is `yes`. `api --maintenance update [cmd]` is an alias. A staged update exits with status 75 so a supported supervisor can restart the server and apply it as root. Update availability remains operator-only.

## Complete setting key index

This index follows the authoritative server key reference in `AI.md` PART 5. It lists each canonical YAML key once with its default and meaning. It excludes project-specific keys declared in `IDEA.md`; those keys use the same configuration rules. Map keys use `{name}` and list entries use `[*]` where applicable.

Defaults with installation-dependent values are shown symbolically or described in the default cell. Secret-valued keys belong in `secrets.yml`, not ordinary `server.yml`. Use `api --maintenance config show` to inspect effective values and their supplying layers without exposing secrets.

| YAML key | Default | Meaning |
|---|---|---|
| `server.port` | `{random}` | Listen port; empty picks a free port in the 64xxx range at first run, then keeps it |
| `server.address` | `"[::]"` | Listen address; quote it, a bare `[::]` is a YAML list (default dual-stack) |
| `server.mode` | `production` | `production`, `development` or `debug` (explicit opt-in) |
| `server.fqdn` | `{hostname}` | Host name detected at first run, informational: `DOMAIN` fixes the public host |
| `server.api_version` | `v1` | API version prefix of `/api/{api_version}/` routes |
| `server.pid` | `true` | Create and check the PID file at start (false: none outside containers) |
| `server.daemonize` | `false` | Detach from the terminal at start (a service manager is the normal way) |
| `server.baseurl` | `/` | Path prefix when served below a sub-path; empty or `/` serves from the root |
| `server.token` | `(generated)` | Operator token (secret): generated at first run when empty, kept in `secrets.yml` |
| `config.dir` | `{config_dir}` | Configuration directory (`--config`, then `CONFIG_DIR`, then the platform default; the file locates itself through these, so the app never writes this key to the file, and a value an operator writes here is accepted but informational and never used to find the file) |
| `data.dir` | `{data_dir}` | Data directory (`--data`, then `DATA_DIR`, then this key) |
| `data.cve.source` | `"https://services.nvd.nist.gov/rest/json/cves/2.0"` | NVD (NIST National Vulnerability Database) |
| `data.cve.api_key` | `""` | Optional NVD API key (secret) |
| `data.trivy.enabled` | `false` | Aqua Trivy vulnerability database (optional, for container scanning) |
| `data.trivy.source` | `"ghcr.io/aquasecurity/trivy-db:2"` | Trivy database source (OCI layer, schema version 2) |
| `cache.dir` | `{cache_dir}` | Cache directory (`--cache`, then `CACHE_DIR`, then this key) |
| `cache.type` | `memory` | `none`, `memory`, `valkey` or `redis` (valkey or redis for an external cache) |
| `cache.url` | `""` | Connection URL; when set it wins over host, port, password and db |
| `cache.host` | `localhost` | Individual connection settings (alternative to url) |
| `cache.port` | `6379` | Cache port |
| `cache.username` | `""` | ACL username (Redis 6+) |
| `cache.password` | `""` | Cache password (secret) |
| `cache.db` | `0` | Cache database number |
| `cache.tls` | `false` | TLS settings (for secure connections) |
| `cache.tls_skip_verify` | `true` | true = accept any certificate (self-signed); a set `cache.tls_ca` with no mode stated verifies the certificate instead ("TLS", `verify-full`) |
| `cache.tls_ca` | `""` | Private CA and client certificate |
| `cache.tls_cert` | `""` | Client certificate for TLS |
| `cache.tls_key` | `""` | Client key for TLS |
| `cache.pool_size` | `10` | Connection pool |
| `cache.min_idle` | `2` | Minimum idle connections |
| `cache.timeout` | `5s` | Operation timeout |
| `cache.prefix` | `"{project_name}:"` | Key prefix to avoid collisions (use unique prefix per app) |
| `cache.ttl` | `1h` | TTL of an entry a project writes without naming its own; every content type of "Cache TTL Defaults" keeps its own fixed TTL, which this key never changes |
| `db.driver` | `sqlite` | `sqlite`, `libsql`, `postgres`, `mysql` (`mariadb`) or `mssql`; empty keeps the SQLite default (MongoDB is only a project-specific block, never `db.driver`) |
| `db.url` | `""` | Full connection URL; empty uses SQLite at `{db_dir}/server.db`; when set it wins over host, port, name, username and password; `${DATABASE_URL}` ties it to the environment |
| `db.token` | `""` | libSQL auth token (secret, kept in `secrets.yml`; "Secrets File") |
| `db.host` | `localhost` | Database host (remote drivers) |
| `db.port` | `""` | Database port; empty uses the driver default (PostgreSQL `5432`, MySQL and MariaDB `3306`, SQL Server `1433`) |
| `db.name` | `{project_name}` | Database name |
| `db.username` | `{project_name}` | Database user |
| `db.password` | `""` | Database password (secret); `${DB_PASSWORD}` ties it to the environment |
| `db.sslmode` | `""` | `disable`, `prefer`, `require`, `verify-ca` or `verify-full`; empty: TLS only when the connection string asks for it ("TLS") |
| `db.cache.path` | `{data_dir}/db/cache.db` | Local SQLite mirror file kept beside a remote primary database |
| `db.cache.sync_interval` | `30s` | How often the mirror pulls changes from the remote |
| `db.cache.max_age` | `1h` | Mirror age after which a read goes to the remote while it is reachable |
| `db.pool.max_open` | `25` | Max open connections |
| `db.pool.max_idle` | `5` | Max idle connections |
| `db.pool.max_lifetime` | `5m` | Max connection lifetime |
| `db.pool.max_idle_time` | `1m` | Max idle time before close |
| `db.ssl_ca` | `""` | Private CA file added to the system trust roots for verified TLS connections, including libSQL |
| `db.ssl_cert` | `""` | Client certificate path (mutual TLS); supported by libSQL for its HTTPS pipeline requests |
| `db.ssl_key` | `""` | Client key path (mutual TLS); supported by libSQL for its HTTPS pipeline requests |
| `log.dir` | `{log_dir}` | Log directory (`--log`, then `LOG_DIR`, then this key) |
| `log.level` | `""` | `debug`, `info`, `warn` or `error`; empty follows the mode |
| `log.access.type` | `apache` | Access log layout: `apache`, `nginx`, `json` or `custom` |
| `log.access.file` | `access.log` | Access log file name inside `log.dir` |
| `log.error.file` | `error.log` | Error log file name inside `log.dir` |
| `log.custom` | `""` | Format string of the ACCESS log when `log.access.type` is `custom` (`custom` is accepted for the access log only; every other kind keeps the formats of its own row in "Log Files", and a `type: custom` set on another kind is invalid and ignored with one warning, the kind keeping its default). `log.access.custom` wins over this key. When the type is `custom` and both are empty, the access log uses its default layout, `apache`, with ONE warning; a configuration is never rejected for it ("Startup Never Fails") |
| `log.access.custom` | `""` | The access log's own format string, used when `log.access.type` is `custom`; it wins over `log.custom`; an empty value falls back to `log.custom`, and when both are empty the access log uses `apache` with ONE warning |
| `log.rotate` | `weekly,50MB` | Rotation policy for every log: any combination the "Rotation Options" table lists (`never`, `daily`, `weekly`, `monthly`, `yearly`, a size alone such as `50MB` or `1GB`, or a time and a size joined by a comma, whichever comes first) |
| `log.keep` | `none` | Rotated files kept: `none` deletes each file right after rotation, `N` keeps N files, `Nd`, `Nw` and `Nm` keep files for N days, weeks or months, `forever` never deletes ("Retention Options") |
| `log.compress` | `false` | Compress rotated files of every log kind with gzip (only useful when `log.keep` is not `none`); a kind's own `{kind}.compress` (for example `log.audit.compress`) wins |
| `log.access.rotate` | `monthly` | Rotation policy of the access log, overriding `log.rotate` |
| `log.server.type` | `text` | Server log format |
| `log.error.type` | `text` | Error log format |
| `log.audit.enabled` | `true` | Write the audit log |
| `log.audit.type` | `json` | Audit log format |
| `log.audit.rotate` | `daily` | Rotation policy of the audit log |
| `log.audit.compress` | `false` | Compress rotated logs (only useful if keep > 0) |
| `log.security.type` | `fail2ban` | Security log format |
| `log.debug.enabled` | `false` | Debug log has an enabled flag since it's for troubleshooting only |
| `log.debug.type` | `text` | Debug log format |
| `log.syslog.enabled` | `false` | requires a valid address when enabled |
| `log.syslog.forward_debug` | `false` | true also forwards the debug stream to this sink only |
| `log.syslog.address` | `""` | Syslog target `host:port` or Unix socket path; empty = no syslog |
| `log.syslog.transport` | `udp` | `udp`, `tcp` or `tls` |
| `log.syslog.app_name` | `"{project_name}"` | Syslog APP-NAME |
| `log.syslog.facility` | `user` | Syslog facility |
| `log.syslog.tls_verify_peer` | `true` | Verify the syslog server certificate (TLS only) |
| `log.syslog.tls_ca_file` | `""` | CA bundle for the syslog server |
| `log.syslog.tls_client_cert_file` | `""` | Client certificate for mutual TLS to syslog |
| `log.syslog.tls_client_key_file` | `""` | Client key for mutual TLS to syslog |
| `log.audit.file` | `audit.log` | Audit log file name inside `log.dir`: 1–64 characters of `[A-Za-z0-9._-]`; a name that ends in `.anchor` or equals another log file of the server (`server.log`, `access.log`, `error.log`, `security.log`, `debug.log`) is invalid, because the anchor `{stem}.anchor` or the other stream would share the file |
| `log.audit.keep` | `none` | none, N, Nd, Nw, Nm, or `forever` (never deleted) ("Audit Log Retention") |
| `log.audit.group` | `""` | System mode: an existing group that may read the audit log; empty = none |
| `log.audit.include_user_agent` | `true` | Add the User-Agent to audit entries |
| `output.color` | `auto` | Color of the server's own terminal output: `auto`, or any truthy or falsey value (`--color`, `{PROJECT_NAME}_OUTPUT_COLOR`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `output.emoji` | unset | Truthy or falsey forces emojis on or off; unset is automatic (`{PROJECT_NAME}_OUTPUT_EMOJI`); a non-empty `NO_COLOR` overrides it (PART 8) |
| `metrics.loki.url` | `""` | Loki push URL; empty = no Loki forwarding |
| `metrics.loki.token.push` | `""` | Bearer token sent to Loki on every push (secret, set by the operator, never generated) |
| `metrics.loki.token.pull` | `""` | Token that protects `/server/metrics/loki` (secret, generated into `secrets.yml` when unset) |
| `metrics.loki.enabled` | `false` | Forward logs to Loki; requires a valid `metrics.loki.url` |
| `metrics.loki.debug` | `false` | true also forwards the debug stream to this sink only |
| `metrics.loki.tenant` | `""` | Loki tenant ID (`X-Scope-OrgID`) |
| `metrics.loki.username` | `""` | secret for Basic authentication |
| `metrics.loki.password` | `""` | secret for Basic authentication |
| `metrics.loki.environment` | `""` | Value of the `environment` label |
| `metrics.enabled` | `true` | Serve the metrics endpoint |
| `metrics.root.enabled` | `true` | Also serve metrics at the root path |
| `metrics.allow_unauthenticated` | `false` | Skip metrics token checks, for firewalled internal networks only |
| `metrics.prometheus.token` | `""` | Per-service bearer tokens - generated into secrets.yml when unset |
| `metrics.grafana.token` | `""` | Bearer token for Grafana scrapes (secret) |
| `metrics.include_system` | `true` | Include system metrics (CPU, memory, disk) |
| `metrics.include_runtime` | `true` | Include runtime metrics |
| `metrics.duration_buckets` | `[0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10]` | Histogram buckets for request duration (seconds) |
| `metrics.size_buckets` | `[100, 1000, 10000, 100000, 1000000, 10000000]` | Histogram buckets for request size (bytes) |
| `ssl.enabled` | `false` | Serve HTTPS directly (false: plain HTTP behind a reverse proxy) |
| `ssl.letsencrypt.enabled` | `false` | Obtain and renew certificates from Let's Encrypt |
| `ssl.cert` | `""` | Manual certificate path (PEM, full chain; user managed, no auto-renewal); when set and loadable the pair is used INSTEAD of auto-detection |
| `ssl.key` | `""` | Manual private-key path (PEM); empty means the key is in the `ssl.cert` file; a key without `ssl.cert` is ignored with ONE warning; a pair that cannot be loaded is ONE warning and auto-detection applies ("Startup Never Fails") |
| `ssl.min_version` | `"TLS1.2"` | TLS1.2, TLS1.3 |
| `ssl.letsencrypt.email` | `""` | ACME account e-mail; empty uses `contact.admin.email` |
| `ssl.letsencrypt.challenge` | `http-01` | http-01, tls-alpn-01, dns-01 |
| `ssl.letsencrypt.staging` | `false` | Use staging server for testing |
| `ssl.letsencrypt.domains` | `[]` | Certificate domains |
| `ssl.letsencrypt.dns_provider` | `""` | DNS provider ID; used by the `dns-01` challenge only |
| `ssl.letsencrypt.dns_credentials` | `{}` | ONE flat map of the provider's lego environment variable names to string values; credential values are encrypted in `secrets.yml`, while `DNSUPDATE_TSIG_FILE` is a non-secret path kept in `server.yml` |
| `limit.read.requests` | `120` | per minute per IP (per token when authenticated) |
| `limit.read.window` | `60` | Window in seconds of the `read` class |
| `limit.write.requests` | `10` | per minute per IP (per token when authenticated) |
| `limit.write.window` | `60` | Window in seconds of the `write` class |
| `limit.health.requests` | `120` | per minute per IP (per token when authenticated) (health/status endpoints) |
| `limit.health.window` | `60` | Window in seconds of the `health` class |
| `limit.strict.requests` | `10` | Token issue, reveal, rotate and revoke: requests per window |
| `limit.strict.window` | `900` | Window in seconds of the `strict` class |
| `limit.auth_failures.requests` | `5` | Failed authentications per IP before lockout |
| `limit.auth_failures.window` | `900` | Window in seconds of the `auth_failures` class |
| `limit.auth_failures.prefix_requests` | `20` | Failed comparisons against one token prefix, all IPs together |
| `limit.auth_failures.global_requests` | `1000` | failed attempts server-wide |
| `limit.global_burst` | `240` | per minute per IP (per token when authenticated) (absolute ceiling across all endpoint types) |
| `limit.max_body_size` | `10MB` | Largest accepted request body |
| `limit.max_active_requests` | `CPU-scaled` | Optional override; omitted, it is `max(32, min(4096, logical CPUs × 64))` |
| `limit.read_timeout` | `30s` | HTTP read timeout |
| `limit.write_timeout` | `30s` | HTTP write timeout |
| `limit.idle_timeout` | `120s` | HTTP keep-alive idle timeout |
| `compression.enabled` | `true` | Compress responses (gzip, brotli) when the client accepts it |
| `compression.level` | `5` | Compression level 1-9 |
| `compression.types` | `[text/html, text/css, text/javascript, application/json, application/xml]` | MIME types to compress |
| `web.cors` | `"*"` | `*` (default: origin resolution continues), `fqdn`, `remote`, an origin list or a mix; empty = no CORS |
| `web.hsts.enabled` | `true` | Send the `Strict-Transport-Security` header |
| `web.hsts.max_age_seconds` | `63072000` | HSTS lifetime in seconds (2 years, preload-list eligible) |
| `web.hsts.include_subdomains` | `true` | Add `includeSubDomains` to the HSTS header |
| `web.hsts.preload` | `true` | Add `preload` to the HSTS header |
| `web.reports.rate_limit_per_minute` | `60` | Public reports endpoints: refill rate per IP |
| `web.reports.rate_limit_per_ip_burst` | `10` | Token-bucket capacity per IP |
| `web.headers.coop` | `"unsafe-none"` | Modern / privacy / cross-origin headers — see subsections below |
| `web.headers.coep` | `"unsafe-none"` | Cross-Origin-Embedder-Policy |
| `web.headers.corp` | `"cross-origin"` | Cross-Origin-Resource-Policy |
| `web.headers.origin_agent_cluster` | `true` | Send the `Origin-Agent-Cluster` header |
| `web.headers.cross_domain_policies` | `"none"` | X-Permitted-Cross-Domain-Policies |
| `web.headers.dns_prefetch_control` | `""` | "" = omit (browser default) |
| `web.headers.honor_sec_gpc` | `true` | Treat a `Sec-GPC: 1` request as an opt-out of sale and sharing |
| `web.headers.honor_dnt` | `false` | DNT is dead in modern browsers — off by default |
| `web.headers.sec_fetch_validation` | `true` | Reject cross-site state-changing requests on frontend routes only (a CSRF defense layer) |
| `web.headers.server_timing_in_debug_only` | `true` | never emit Server-Timing in production |
| `web.headers.clear_site_data_on_consent_withdrawal` | `true` | Send `Clear-Site-Data` when consent is withdrawn |
| `web.headers.clear_site_data_execution_contexts` | `false` | `true`: token-revocation responses also send `executionContexts`, which reloads open SPA tabs (Forget, which revokes nothing, never does) |
| `web.headers.nel_enabled` | `true` | Send Network Error Logging headers |
| `web.headers.nel_max_age_seconds` | `2592000` | NEL `max_age` in seconds (30 days) |
| `web.headers.nel_include_subdomains` | `true` | NEL covers subdomains |
| `web.headers.nel_sample_rate` | `1.0` | 0.0..1.0 — sample failures to control volume |
| `web.csp.enabled` | `true` | Send the `Content-Security-Policy` header |
| `web.csp.mode` | `enforce` | enforce \| report-only |
| `web.csp.reports_enabled` | `true` | Accept and store CSP violation reports |
| `web.csp.reports_sample_rate` | `1.0` | Share of CSP violation reports that are stored, `0.0` to `1.0` |
| `web.robots.allow` | `- / - /api` | `robots.txt` Allow lines |
| `web.robots.deny` | `- /server/{admin_path}` | `robots.txt` Disallow lines |
| `web.security.report_url` | `"https://github.com/{project_org}/{project_name}/security/advisories/new"` | Primary contact — GitHub private vulnerability reporting |
| `web.security.keyservers` | `- keys.openpgp.org` | PGP keyservers the security key is published to |
| `web.security.expires` | `"{1year}"` | Auto-calculated 1 year from generation |
| `web.llms.include_endpoints` | `true` | Auto-generate endpoint list from routes |
| `web.llms.include_schemas` | `false` | Include request/response schemas (verbose) |
| `web.llms.custom_sections` | `[]` | Sections appended after the generated ones, in this order |
| `web.ui.theme` | `dark` | Default theme for visitors without a theme cookie |
| `web.ui.accent` | `""` | Six-digit `#RRGGBB` brand color; invalid values are ignored with a warning, and the server derives per-theme shades that meet text contrast requirements |
| `web.announcements.enabled` | `true` | Show announcement banners |
| `web.announcements.messages` | `[]` | List of announcement messages |
| `web.csrf.enabled` | `true` | CSRF protection; disable only for an API-only deployment with no browser forms |
| `web.csrf.secure` | `auto` | `Secure` flag of the CSRF cookie: `auto` follows the scheme |
| `web.csrf.exempt_paths` | `[]` | Frontend paths exempt from CSRF (globs); `/api/**` never needs one |
| `web.headers.clear_site_data_on_token_revocation` | `true` | Send `Clear-Site-Data` when a token is revoked |
| `web.security.policy` | `""` | Disclosure policy page body (Markdown); empty uses the built-in safe-harbor text |
| `security.encryption_key` | `""` | Base64 key (32 bytes) for data at rest; empty = generated at first run (secret) |
| `security.encryption_key_version` | `1` | Version of the at-rest key, raised by each rotation; kept in `secrets.yml` next to the key (not a secret itself) |
| `security.blocklists.enabled` | `true` | Master enable/disable for all blocklist enforcement |
| `security.blocklists.extra_sources` | `[]` | Blocklist sources the operator adds (the built-in firehol_level1 is always on) |
| `security.allowlist` | `[]` | IPs and CIDR ranges that bypass blocklists and country blocking (the entries of the configuration example are illustrative, never defaults) |
| `security.reports.retention_days` | `365` | Days closed security reports are kept |
| `security.blocked_ips` | `[]` | IPs and CIDR ranges blocked at start (list) |
| `import.max_archive_size` | `1G` | Largest archive accepted by a user-facing import (only when IDEA.md declares one) |
| `import.max_expanded_size` | `4G` | Largest total expanded size of an import |
| `import.max_files` | `10000` | Most files in an import archive |
| `import.max_file_size` | `512M` | Largest single extracted file |
| `import.max_ratio` | `100` | Largest expanded-to-compressed ratio (100 = 100:1) |
| `restore.max_archive_size` | `20GB` | Largest disaster-recovery archive file |
| `restore.max_expanded_size` | `50GB` | Largest total size of the expanded base plus incremental |
| `restore.max_files` | `1000000` | Most entries in the expansion |
| `restore.max_path_length` | `4096` | Longest entry path in bytes |
| `proxy.trusted` | `[]` | Additional IPs/CIDRs to trust (the always-trusted ranges are never listed here) |
| `proxy.ip_header` | `auto` | Header that carries the client IP |
| `url_detection.learning` | `true` | Enable smart domain learning |
| `url_detection.min_samples` | `3` | Trusted-proxy requests before a learned host counts (integer from 1 to 1000) |
| `url_detection.sample_window` | `5m` | Time window for pattern analysis (duration from 1m to 24h) |
| `url_detection.log_changes` | `true` | Log domain changes to application log |
| `url_detection.live_reload` | `true` | Allow live reload without restart |
| `token.cookie_max_age` | `1y` | Owner cookie lifetime; sliding, refreshed on use |
| `token.idle_purge_days` | `0` | Delete owners with no resources after this many idle days; 0 = never |
| `token.max_linked` | `25` | Most active linked tokens per owner |
| `notify.email.smtp_host` | `""` | SMTP host; empty autodetects a local server |
| `notify.email.smtp_port` | `587` | SMTP port |
| `notify.email.smtp_username` | `""` | SMTP user |
| `notify.email.smtp_password` | `""` | SMTP password (secret) |
| `notify.email.smtp_tls` | `auto` | `auto`, `starttls`, `tls` or `none` |
| `notify.email.from_name` | `""` | Sender name; empty = the application title |
| `notify.email.from_email` | `""` | Sender address; empty = `no-reply@{fqdn}` |
| `notify.email.reply_to` | `""` | Reply-To address of outgoing e-mail; empty = none |
| `notify.database_error.enabled` | `true` | Notify on repeated database errors |
| `notify.database_error.failures` | `3` | Failures before notifying |
| `notify.database_error.repeat` | `24h` | Minimum time between repeats |
| `notify.disk_low.enabled` | `true` | Notify when free disk space is low |
| `notify.disk_low.threshold_percent` | `85` | Used-space percent that triggers it |
| `notify.disk_low.repeat` | `24h` | Minimum time between repeats |
| `notify.webui.position` | `top-right` | Toast position |
| `notify.webui.duration` | `3` | Success and info toast seconds (0 = manual) |
| `notify.webui.warning_duration` | `5` | Warning toast seconds (0 = manual) |
| `notify.email.events_startup` | `false` | E-mail on startup |
| `notify.email.events_shutdown` | `false` | E-mail on shutdown |
| `notify.email.events_backup_complete` | `false` | E-mail on backup complete |
| `notify.email.events_backup_failed` | `true` | E-mail on backup failed |
| `notify.email.events_ssl_expiring` | `true` | E-mail on ssl expiring |
| `notify.email.events_ssl_renewed` | `false` | E-mail on ssl renewed |
| `notify.email.events_ssl_renewal_failed` | `true` | E-mail on ssl renewal failed |
| `notify.email.events_security_alert` | `true` | E-mail on security alert |
| `notify.email.events_scheduler_error` | `true` | E-mail on scheduler error |
| `notify.email.events_update_available` | `false` | E-mail on update available |
| `notify.email.events_update_installed` | `true` | E-mail on update installed |
| `notify.email.events_update_failed` | `true` | E-mail on update failed |
| `notify.email.events_update_staged` | `true` | E-mail on update staged |
| `notify.email.events_ip_blocked` | `false` | E-mail on an IP block other than the abuse-detection block, which always emails (through the `security_alert` template) |
| `contact.admin.email` | `"webmaster@{fqdn}"` | Server-internal recipient (RFC 2142 role mailbox, never public); empty is the same as unset. |
| `contact.admin.webhooks_telegram` | `""` | Telegram webhook URL for admin contact messages |
| `contact.admin.webhooks_discord` | `""` | Discord webhook URL for admin contact messages |
| `contact.admin.webhooks_slack` | `""` | Slack webhook URL for admin contact messages |
| `contact.admin.webhooks_generic` | `""` | Generic webhook URL for admin contact messages |
| `contact.security.email` | `"security@{fqdn}"` | RFC 2142 standard role mailbox |
| `contact.security.webhooks_telegram` | `""` | Telegram webhook URL for security contact messages |
| `contact.security.webhooks_discord` | `""` | Discord webhook URL for security contact messages |
| `contact.security.webhooks_slack` | `""` | Slack webhook URL for security contact messages |
| `contact.security.webhooks_generic` | `""` | Generic webhook URL for security contact messages |
| `contact.abuse.email` | `""` | RFC 2142 standard role mailbox is abuse@{fqdn} — opt in explicitly |
| `contact.abuse.webhooks_telegram` | `""` | Telegram webhook URL for abuse contact messages |
| `contact.abuse.webhooks_discord` | `""` | Discord webhook URL for abuse contact messages |
| `contact.abuse.webhooks_slack` | `""` | Slack webhook URL for abuse contact messages |
| `contact.abuse.webhooks_generic` | `""` | Generic webhook URL for abuse contact messages |
| `contact.dpo.name` | `""` | Data protection officer name |
| `contact.dpo.email` | `""` | Data protection officer e-mail |
| `contact.general.email` | `""` | General contact e-mail; empty means there is no PUBLIC general address (`{api_contact}` is omitted and the privacy page's DPO fallback shows no address) while delivery to the `general` recipient still goes to `contact.admin.email` ("Resolution Order Per Role") |
| `contact.general.webhooks_telegram` | `""` | Telegram webhook URL for general contact messages |
| `contact.general.webhooks_discord` | `""` | Discord webhook URL for general contact messages |
| `contact.general.webhooks_slack` | `""` | Slack webhook URL for general contact messages |
| `contact.general.webhooks_generic` | `""` | Generic webhook URL for general contact messages |
| `scheduler.geoip_update.enabled` | `true` | Run the geoip update task |
| `scheduler.geoip_update.schedule` | `"0 3 * * 0"` | Cron expression or `@every {duration}` |
| `scheduler.geoip_update.retry_on_fail` | `true` | Retry the geoip update task after a failure |
| `scheduler.geoip_update.retry_delay` | `1h` | Wait before the retry |
| `scheduler.blocklist_update.enabled` | `true` | Run the blocklist update task |
| `scheduler.blocklist_update.schedule` | `"0 4 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.blocklist_update.retry_on_fail` | `true` | Retry the blocklist update task after a failure |
| `scheduler.blocklist_update.retry_delay` | `1h` | Wait before the retry |
| `scheduler.cve_update.enabled` | `true` | Run the cve update task |
| `scheduler.cve_update.schedule` | `"0 5 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.cve_update.retry_on_fail` | `true` | Retry the cve update task after a failure |
| `scheduler.cve_update.retry_delay` | `5m` | Wait before the retry |
| `scheduler.log_rotation.enabled` | `true` | Run the log rotation task |
| `scheduler.log_rotation.schedule` | `"0 0 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.token_cleanup.enabled` | `true` | Run the token cleanup task |
| `scheduler.token_cleanup.schedule` | `"@every 15m"` | Cron expression or `@every {duration}` |
| `scheduler.backup_daily.enabled` | `true` | Run the backup daily task |
| `scheduler.backup_daily.schedule` | `"0 2 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.ssl_renewal.enabled` | `true` | Run the ssl renewal task |
| `scheduler.ssl_renewal.schedule` | `"0 3 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.healthcheck_self.enabled` | `true` | Run the healthcheck self task |
| `scheduler.healthcheck_self.schedule` | `"@every 5m"` | Cron expression or `@every {duration}` |
| `scheduler.tor_health.enabled` | `true` | Run the tor health task |
| `scheduler.tor_health.schedule` | `"@every 10m"` | Cron expression or `@every {duration}` |
| `scheduler.timezone` | `America/New_York` | Timezone of scheduled tasks |
| `scheduler.catch_up_window` | `1h` | Catch-up window |
| `scheduler.cookie_key_rotation.schedule` | `"20 3 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.update_check.schedule` | `"0 6 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.update_check.enabled` | `true` | Run the update check task |
| `scheduler.public_ip_refresh.schedule` | `"@every 12h"` | Cron expression or `@every {duration}` |
| `scheduler.public_ip_refresh.enabled` | `true` | Run the public ip refresh task |
| `scheduler.keyserver_retry.schedule` | `"@every 15m"` | Cron expression or `@every {duration}` |
| `scheduler.keyserver_retry.enabled` | `true` | Run the keyserver retry task |
| `scheduler.backup_hourly.schedule` | `"@hourly"` | Cron expression or `@every {duration}` |
| `scheduler.backup_hourly.enabled` | `false` | Run the backup hourly task |
| `scheduler.database_check.schedule` | `"@every 1m"` | Cron expression or `@every {duration}` |
| `scheduler.disk_check.schedule` | `"@every 5m"` | Cron expression or `@every {duration}` |
| `scheduler.security_cleanup.enabled` | `true` | Run the security cleanup task |
| `scheduler.security_cleanup.schedule` | `"30 3 * * *"` | Cron expression or `@every {duration}` |
| `scheduler.ip_block_cleanup.enabled` | `true` | Run the ip block cleanup task |
| `scheduler.ip_block_cleanup.schedule` | `"@every 1m"` | Cron expression or `@every {duration}` |
| `scheduler.health_probe.enabled` | `true` | Run the health probe task |
| `scheduler.health_probe.schedule` | `"@every 30s"` | Cron expression or `@every {duration}` |
| `scheduler.i2p_health.enabled` | `true` | Run the i2p health task |
| `scheduler.i2p_health.schedule` | `"@every 10m"` | Cron expression or `@every {duration}` |
| `scheduler.disk_check.enabled` | `true` | Run the disk check task |
| `scheduler.database_check.enabled` | `true` | Run the database check task |
| `maintenance.self_healing.retry_interval` | `30s` | Time between recovery attempts |
| `maintenance.self_healing.max_attempts` | `0` | Attempts before giving up; 0 = unlimited |
| `maintenance.cleanup.disk_threshold` | `90` | Start cleanup above this used-disk percent |
| `maintenance.cleanup.log_retention_days` | `7` | Days of logs kept by cleanup |
| `maintenance.notify.on_enter` | `true` | Email when maintenance mode starts (the `maintenance_entered` template, to `contact.admin.email`; needs email configured) |
| `maintenance.notify.on_exit` | `true` | The one switch of the `maintenance_recovered` email, sent to `contact.admin.email` when the server leaves maintenance mode (needs email configured); it gates no other notification, and the `server.maintenance_exited` audit event is written either way |
| `backup.dir` | `{backup_dir}` | Backup directory (`--backup`, then `BACKUP_DIR`, then this key) |
| `backup.encryption.password` | `""` | Backup password (secret, kept in `secrets.yml`); when set, backups are encrypted with it |
| `backup.encryption.enabled` | `false` | Derived and read-only: `true` exactly when a backup password is set, so it is `false` until the operator sets one (the password is optional) |
| `backup.retention.max_backups` | `1` | Most backups kept (1-365) |
| `backup.retention.keep_weekly` | `0` | Weekly backups kept (0-52) |
| `backup.retention.keep_monthly` | `0` | Monthly backups kept (0-12) |
| `backup.retention.keep_yearly` | `0` | Yearly backups kept (0-10) |
| `backup.retention.max_total_size` | `"10%"` | Hard cap on the total size of all backups |
| `cli.binary_download.dir` | `{data_dir}/cli` | Directory holding the release files the server distributes (a directory: a change needs a restart) |
| `cli.binary_download.require_auth` | `false` | `true`: the CLI binary download needs an `Authorization: Bearer` token; `false`: it is public |
| `update.branch` | `stable` | Release channel |
| `update.auto_install` | `false` | Install updates the update check finds (false: notify only) |
| `update.defer_days` | `0` | Adopt a release only after it is this many days old (0-365) |
| `update.cli_min_version` | `""` | Lowest CLI version the server accepts; empty = no minimum |
| `tor.enabled` | `true` | Truthy or falsy: start the hidden service when the `tor` binary exists; false never starts Tor |
| `tor.contact_email` | `""` | E-mail shown on Tor responses; empty = none |
| `tor.binary` | `""` | Path to Tor binary (auto-detected if empty) Leave empty for auto-detection (recommended) |
| `tor.expose` | `false` | Publish the `.onion` address in `/api/autodiscover` |
| `tor.use_network` | `false` | Send outbound requests through Tor |
| `i2p.enabled` | `false` | Truthy or falsy; the default is true in an application container and false elsewhere |
| `i2p.expose` | `false` | Publish the `.b32.i2p` address in `/api/autodiscover` |
| `i2p.binary` | `""` | Path of `i2pd`; empty = detect |
| `i2p.sam_address` | `""` | External SAM bridge `host:port`, used only when no `i2pd` binary exists |
| `geoip.deny_countries` | `[]` | Block these ISO country codes |
| `geoip.allow_countries` | `[]` | Allow only these ISO country codes (wins over deny) |
| `geoip.unknown_behavior` | `allow` | Keep these unrestricted even when an allowlist is set unless overridden |
| `geoip.tor_behavior` | `allow` | `allow` or `block` for Tor requests: the requests classified by "Tor Request Detection" (the `Host` matches `tor.onion_address`); no exit-node list is used |
| `geoip.content_restrictions` | `{}` | Map of ISO country code to restricted content IDs |
| `geoip.presets` | `{}` | Named country lists reused in allow and deny |
| `privacy.data.sold` | `false` | Declare that user data is sold (true selects the sale notice) |
| `privacy.data.stored_on_server` | `true` | Where is user data stored? All data on this server (not third-party cloud) |
| `privacy.data.sharing` | `[{condition: analytics, when: "Tracking configured (tracking.type set) AND user consents", data: "Page views, browser type, country; the provider also receives the visitor's IP address, because the visitor's browser contacts it"}, {condition: email, when: "SMTP configured for sending emails", data: "Email address, message content"}, {condition: user_initiated, when: "User explicitly shares content (social buttons, exports)", data: "Whatever user chooses to share"}]` | When data MAY be shared with third parties |
| `privacy.retention.period` | `""` | How long user data is kept (shown on the privacy page; empty = the translated built-in text) |
| `privacy.retention.export_available` | `true` | Can users export their data? |
| `privacy.retention.deletion_available` | `true` | Can users delete their account? |
| `privacy.consent.show_until_acknowledged` | `true` | Show the banner until the visitor acts |
| `privacy.consent.message` | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data is stored on our servers and is never sold."` | Non-essential cookies and tracking are OPT-IN |
| `privacy.consent.message_if_sold` | `"In accordance with the EU GDPR law this message is being displayed. We use cookies for essential site functionality and, with your consent, for preferences and analytics. Your data may be shared with or sold to third parties as described in our Privacy Policy."` | Banner message when `privacy.data.sold` is `true` (dynamic) |
| `privacy.consent.policy_text` | `"Privacy Policy"` | Privacy policy link |
| `privacy.consent.policy_url` | `"/server/privacy"` | Privacy policy URL |
| `privacy.consent.policy_version` | `"1"` | Policy version recorded with every consent event |
| `privacy.consent.buttons_decline` | `"Decline"` | Decline button text |
| `privacy.consent.buttons_accept` | `"I Agree"` | Accept button text |
| `privacy.consent.show_preferences` | `true` | Show "Manage Preferences" link for granular control |
| `privacy.consent.preferences_text` | `"Manage Preferences"` | Preferences link text |
| `privacy.cookies.preferences_enabled` | `true` | Offer the preferences cookie category |
| `privacy.cookies.analytics_enabled` | `true` | Offer the analytics cookie category |
| `privacy.third_party.services` | `[]` | Third-party services declared to visitors (list) |
| `compliance.gdpr` | `false` | All disabled by default - enable individually |
| `compliance.ccpa` | `false` | Declare CCPA compliance |
| `compliance.hipaa` | `false` | Declare HIPAA compliance |
| `compliance.soc2` | `false` | Declare SOC2 compliance |
| `compliance.pci_dss` | `false` | Declare PCI_DSS compliance |
| `compliance.iso27001` | `false` | Declare ISO27001 compliance |
| `compliance.fedramp` | `false` | Declare FEDRAMP compliance |
| `compliance.lgpd` | `false` | Declare LGPD compliance |
| `compliance.pipeda` | `false` | Declare PIPEDA compliance |
| `compliance.appi` | `false` | Declare APPI compliance |
| `compliance.pdpa` | `false` | Declare PDPA compliance |
| `tracking.type` | `""` | `google`, `matomo`, `piwik`, `owa`, `fathom`, `plausible`, `umami`, `simple`, `cloudflare` or `none` |
| `tracking.id` | `""` | Tracking/Site ID (format depends on type) |
| `tracking.url` | `""` | Self-hosted analytics URL (required for matomo, piwik, owa, umami) |
| `third_party.maps.enabled` | `false` | The project's source sets the default |
| `third_party.maps.provider` | `openstreetmap` | openstreetmap or custom |
| `third_party.maps.tile_url` | `"https://tile.openstreetmap.org/{z}/{x}/{y}.png"` | Map tile URL template |
| `third_party.maps.attribution` | `"© OpenStreetMap contributors"` | Map attribution text |
| `third_party.maps.proxy` | `false` | `true`: the server fetches the tiles and no browser contacts the provider (required for Tor and I2P visitors) |
| `third_party.maps.geocoder_url` | `"https://nominatim.openstreetmap.org"` | Geocoder URL |
| `branding.title` | `{app_name}` | The application name shown everywhere (brand, page titles, About, email `{app_name}`): the IDEA.md project variable `app_name` (the display name, for example `Jokes API`; `project_name` when `app_name` is absent), never the lowercase slug unless that is the display name; setting the key overrides it |
| `branding.tagline` | `""` | Short slogan: one string, or a map of language tag to string |
| `branding.description` | `""` | Longer description for page metadata (meta and OpenGraph description, manifest, `llms.txt`, health); it never replaces the visible About content, which comes from IDEA.md |
| `branding.favicon` | `""` | https URL, data |
| `branding.logo` | `""` | https URL, data |
| `branding.content.{name}.format` | `md` | `md` (default), `html` or `txt`; `header` and `footer` are `html` only. `{name}` is `header`, `about`, `privacy`, `terms` or `footer` ("Page Content") |
| `branding.content.{name}.body` | (empty) | One string for every language, or a map from language code to string with an optional `default` key (`{ default: ..., fr: ... }`); empty or absent means no entry: the built-in content alone |
| `seo.keywords` | `[]` | Meta keywords (list) |
| `seo.author` | `""` | Author/organization name |
| `seo.og_image` | `""` | OpenGraph image URL for social sharing |
| `seo.twitter_handle` | `""` | Twitter @handle for cards |
| `seo.title_separator` | `" - "` | Separator between the title and the tagline in <title> |
| `seo.meta_tags` | `{}` | Extra <meta name="..." content="..."> tags |
| `seo.canonical` | `""` | Absolute https URL that replaces the request origin in canonical and og:url links |
| `seo.noindex` | `false` | true = every page is marked noindex,nofollow (a private instance) |
| `seo.opengraph.enabled` | `true` | false = no og:* tags |
| `seo.opengraph.type` | `website` | og:type |
| `seo.opengraph.site_name` | `""` | og:site_name |
| `seo.twitter.enabled` | `true` | false = no twitter:* tags |
| `seo.twitter.card` | `summary_large_image` | summary or summary_large_image |
| `seo.twitter.creator` | `""` | @handle of the content creator |
| `seo.verification.google` | `""` | Google Search Console verification code |
| `seo.verification.bing` | `""` | Bing Webmaster Tools |
| `seo.verification.yandex` | `""` | Yandex Webmaster |
| `seo.verification.baidu` | `""` | Baidu Webmaster |
| `seo.verification.pinterest` | `""` | Pinterest verification |
| `seo.verification.facebook` | `""` | Facebook domain verification |
| `seo.verification.custom` | `[]` | Custom meta tags (see below) |
| `seo.sitemap.max_urls` | `50000` | Sitemap protocol limit |
| `seo.sitemap.include_images` | `false` | Add <image:image> entries for each page's images (see "Sitemap images") |
| `seo.feed.max_items` | `50` | Entries per feed |
| `seo.feed.title` | `""` | Channel/feed title |
| `page.contact.enabled` | `true` | Enable the report form (security, abuse, DMCA, privacy) |
| `page.contact.captcha` | `simple` | Captcha type: `simple`, `recaptcha` or `hcaptcha` |
| `page.contact.captcha_site_key` | `""` | Provider keys, required only for recaptcha and hcaptcha (ignored for simple) |
| `page.contact.captcha_secret_key` | `""` | Captcha secret (secret) |
| `page.contact.success_message` | `"Thank you for your message. We'll respond soon."` | Success message after form submission |
| `page.help.content` | `""` | Help page content (markdown supported) Project-specific - must be defined per application |
| `page.help.mcp` | `""` | MCP help section (#project), appended after the base MCP help sections |
| `i18n.default_language` | `en` | Language used when the visitor has no preference |
| `i18n.available_languages` | `[en, es, fr, de, it, ar]` | Languages offered in the language picker (enabled languages); the shown default is the required minimum, and every extra locale the project embeds and registers is added to it |
| `debug.pprof` | `true` | Serve pprof under `/debug/pprof/` in debug mode |
| `debug.log_queries` | `true` | Log SQL queries in debug mode |
| `debug.log_cache` | `true` | Log cache operations in debug mode |
| `debug.log_bodies` | `false` | Log request and response bodies in debug mode |
| `debug.max_body_log_size` | `10KB` | Largest body logged |
| `debug.block_profile_rate` | `1` | Block profile rate (0 = off) |
| `debug.mutex_profile_fraction` | `1` | Mutex profile fraction (0 = off) |
| `debug.runtime_endpoints` | `true` | Serve runtime endpoints in debug mode |
| `healthz.root.enabled` | `false` | Also mount `/healthz` on the same handler as `/server/healthz` |
