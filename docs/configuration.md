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
| `compression` | Gzip response compression, level, and MIME types |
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

Gzip compression is enabled by default at level 5 for HTML, CSS, JavaScript, JSON, and XML responses. `level` must be between 1 and 9; invalid levels or MIME lists use the built-in defaults with a warning.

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

The server enters read-only maintenance mode when its database is unavailable, a critical database write fails, a configuration write fails, or it cannot write to its configuration, data, log, or backup directories. Backup and restore file writes also trigger maintenance for disk-full, permission, quota, or read-only filesystem failures; validation and encryption errors stay isolated to that backup operation. Health routes remain available and report the reason, recovery attempts, and next retry; write requests receive HTTP 503 with `Retry-After` and maintenance headers. Recovery retries every 30 seconds by default, with `maintenance.self_healing.max_attempts: 0` meaning unlimited retries. Disk pressure triggers cleanup using the log-retention and backup-retention policies. See the matching `maintenance` values in the generated configuration.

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

For RFC 2136, select `rfc2136` (also `dnsupdate`) and provide `DNSUPDATE_NAMESERVER`; the older `RFC2136_*` variable spelling is accepted. TSIG and GSS-TSIG credential values receive the same encryption and redaction handling.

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

## Local cache for remote libSQL

`db.cache` configures an optional local SQLite cache for a remote libSQL/Turso database. It is disabled by default. When enabled, reads check the local cache first, writes go to the remote database and then update the cache, and background synchronization keeps cached data fresh. The local cache is a separate SQLite file; SQLite itself does not use this cache option.

```yaml
db:
  cache:
    enabled: true
    path: "${DATA_DIR}/db/cache.db"
    sync_interval: 30s
    offline_mode: true
    max_age: 1h
```

The example follows AI.md PART 10; only `enabled: false` is explicitly identified there as the default, so the cache remains opt-in.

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

Built-in webhook transport names are `telegram`, `discord`, `slack`, `mattermost`, `pushover`, `gotify`, and `generic`. The open map also accepts project-added adapters. URLs and generated per-webhook signing secrets are sensitive and belong in `secrets.yml`; never publish them in ordinary config examples.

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
| `DATABASE_DRIVER` | Initial database driver when `DATABASE_URL` is not set (`sqlite` or `libsql`, including documented aliases) |
| `DATABASE_URL` | First-run database connection string; saved to `secrets.yml` when it contains credentials, otherwise `server.yml` |
| `CACHE_URL` | First-run Valkey/Redis connection string; saved to `secrets.yml` when it contains credentials, otherwise `server.yml` |

First-run-only values are written to configuration and ignored on later starts. Credential-bearing connection strings are stored in the protected secrets file. Do not use an environment variable as a substitute for rotating an already-persisted secret.

## Security and public endpoints

`web.security` configures the RFC 9116 repository report URL, expiry, disclosure policy, and whether the project PGP public key is advertised. The secondary security contact is configured under `contact.security`; security-report storage/encryption settings are under `security`. The root-owned well-known namespace serves the implemented security, LLM-discovery, PGP-key, and active ACME challenge entries; unknown paths return `404`. Reverse-proxy-derived URLs and origins are trusted only when the immediate peer is allowed by `proxy`.

See [Security](security.md) for the public reporting endpoints and [Integrations](integrations.md) for discovery settings.

`notify.disk_low` controls the scheduled disk-space warning. It defaults to enabled, an 85% used threshold, a five-minute check interval, and a 24-hour repeat interval. The check deduplicates the data, log, and backup paths by filesystem and emails on a threshold crossing or after the repeat interval when SMTP is configured. Its `notify.email.events.disk_low` toggle defaults to enabled.

`notify.database_error` controls the database-connection warning. It probes both read and write handles every minute by default and triggers after three consecutive failures; repeated alerts are limited to once per 24 hours while failures continue. The first successful probe logs recovery and resets the failure count without sending another email. Error text has credentials removed. Its `notify.email.events.database_error` toggle defaults to enabled. The example settings are:

```yaml
notify:
  database_error:
    enabled: true
    failures: 3
    check_interval: 1m
    repeat: 24h
```

## Configuration management

The configuration is file-based; the watcher monitors `server.yml`, `server.d/`, `secrets.yml`, and the configured assets directory and re-merges changes. Restart the service only when an affected feature requires it. Sensitive operations such as secret rotation and backup restoration use the CLI maintenance flow and audit logging. The CLI uses its own configuration file and options; see [CLI reference](cli.md).

## Server self-update

`update.branch` accepts `stable`, `beta`, or `devel`; `daily`, `rolling`, `dev`, and `development` normalize to `devel`. The scheduled `update_check` task runs daily at 06:00. By default it only notifies operators; `auto_install: true` stages updates only when the server was started elevated. `defer_days` is limited to 0–365 and applies to scheduled stable/beta checks; devel ignores it. Manual `--update check` and `--update yes` bypass the defer window.

Use `api --update [check|yes|branch stable|beta|devel]`; the default is `yes`. `api --maintenance update [cmd]` is an alias. A staged update exits with status 75 so a supported supervisor can restart the server and apply it as root. Update availability remains operator-only.

## Complete setting key index

This index lists the stable YAML keys exposed by the server configuration model. It excludes user-account settings because this product has no accounts. Map keys use `{key}` and list items use `[*]`; replace those markers with the application-defined map key or list item. The `data` and `page` maps also accept the project-specific entries described above. Webhook transport names are open maps; built-in names are listed in [Contact destinations and webhooks](#contact-destinations-and-webhooks).

The first-run configuration is generated with the effective built-in defaults for the current platform and environment. That generated value is the default for each setting; runtime-derived values (such as the hostname, random port, or container-dependent service defaults) vary by installation. Invalid or unsupported values warn and fall back to the generated default. The preceding sections document the accepted values and behavior for constrained settings. Secret-valued keys are kept in `secrets.yml`, not ordinary `server.yml`.

| YAML key | Value type |
|---|---|
| `cli.binary_download.dir` | `string` |
| `cli.binary_download.require_auth` | `bool` |
| `data.cve.api_key` | `secret string` |
| `data.cve.filter_by_cpe` | `bool` |
| `data.cve.source` | `string` |
| `data.security_dir` | `string` |
| `data.trivy.enabled` | `bool` |
| `data.trivy.source` | `string` |
| `output.color` | `bool` |
| `output.emoji` | `bool` |
| `server.address` | `string` |
| `server.api_version` | `string` |
| `backup.encryption.enabled` | `bool` |
| `backup.encryption.password` | `string` |
| `backup.retention.keep_monthly` | `int` |
| `backup.retention.keep_weekly` | `int` |
| `backup.retention.keep_yearly` | `int` |
| `backup.retention.max_backups` | `int` |
| `backup.retention.max_total_size` | `string` |
| `server.baseurl` | `string` |
| `branding.content.{key}.body` | `interface{}` |
| `branding.content.{key}.format` | `string` |
| `branding.description` | `string` |
| `branding.favicon` | `string` |
| `branding.logo` | `string` |
| `branding.tagline` | `string` |
| `branding.title` | `string` |
| `cache.db` | `int` |
| `cache.host` | `string` |
| `cache.min_idle` | `int` |
| `cache.password` | `string` |
| `cache.pool_size` | `int` |
| `cache.port` | `int` |
| `cache.prefix` | `string` |
| `cache.static` | `bool` |
| `cache.templates` | `bool` |
| `cache.timeout` | `string` |
| `cache.tls` | `bool` |
| `cache.tls_ca` | `string` |
| `cache.tls_cert` | `string` |
| `cache.tls_key` | `string` |
| `cache.tls_skip_verify` | `bool` |
| `cache.ttl` | `string` |
| `cache.type` | `string` |
| `cache.url` | `string` |
| `cache.username` | `string` |
| `compliance.gdpr` | `bool` |
| `compliance.ccpa` | `bool` |
| `compliance.hipaa` | `bool` |
| `compliance.soc2` | `bool` |
| `compliance.pci_dss` | `bool` |
| `compliance.iso27001` | `bool` |
| `compliance.fedramp` | `bool` |
| `compliance.lgpd` | `bool` |
| `compliance.pipeda` | `bool` |
| `compliance.appi` | `bool` |
| `compliance.pdpa` | `bool` |
| `contact.abuse.email` | `string` |
| `contact.abuse.webhooks.{transport}` | `string` |
| `contact.admin.email` | `string` |
| `contact.admin.webhooks.{transport}` | `string` |
| `contact.dpo.name` | `string` |
| `contact.dpo.email` | `string` |
| `contact.dpo.webhooks.{transport}` | `string` |
| `contact.general.email` | `string` |
| `contact.general.webhooks.{transport}` | `string` |
| `contact.security.email` | `string` |
| `contact.security.webhooks.{transport}` | `string` |
| `web.csrf.cookie_name` | `string` |
| `web.csrf.enabled` | `bool` |
| `web.csrf.exempt_paths[*]` | `[]string` |
| `web.csrf.header_name` | `string` |
| `web.csrf.secure` | `string` |
| `web.csrf.token_length` | `int` |
| `db.cache.enabled` | `bool` |
| `db.cache.max_age` | `string` |
| `db.cache.offline_mode` | `bool` |
| `db.cache.path` | `string` |
| `db.cache.sync_interval` | `string` |
| `db.driver` | `string` |
| `db.pool.max_idle` | `int` |
| `db.pool.max_idle_time` | `string` |
| `db.pool.max_lifetime` | `string` |
| `db.pool.max_open` | `int` |
| `db.token` | `string` |
| `db.url` | `string` |
| `debug.block_profile_rate` | `int` |
| `debug.log_bodies` | `bool` |
| `debug.log_cache` | `bool` |
| `debug.log_queries` | `bool` |
| `debug.max_body_log_size` | `string` |
| `debug.mutex_profile_fraction` | `int` |
| `debug.pprof` | `bool` |
| `debug.runtime_endpoints` | `bool` |
| `server.fqdn` | `string` |
| `geoip.allow_countries[*]` | `[]string` |
| `geoip.deny_countries[*]` | `[]string` |
| `geoip.enabled` | `bool` |
| `geoip.presets.{key}` | `map value` |
| `healthz.root.enabled` | `bool` |
| `i18n.available_languages[*]` | `[]string` |
| `i18n.default_language` | `string` |
| `i2p.binary` | `string` |
| `i2p.bootstrap_timeout` | `int` |
| `i2p.enabled` | `bool` |
| `i2p.expose` | `bool` |
| `i2p.inbound_length` | `int` |
| `i2p.inbound_quantity` | `int` |
| `i2p.outbound_length` | `int` |
| `i2p.outbound_quantity` | `int` |
| `i2p.sam_address` | `string` |
| `i2p.signature_type` | `int` |
| `i2p.virtual_port` | `int` |
| `limit.idle_timeout` | `string` |
| `limit.max_body_size` | `string` |
| `limit.read_timeout` | `string` |
| `limit.write_timeout` | `string` |
| `log.access.custom` | `string` |
| `log.access.filename` | `string` |
| `log.access.format` | `string` |
| `log.access.keep` | `string` |
| `log.access.rotate` | `string` |
| `log.app.custom` | `string` |
| `log.app.filename` | `string` |
| `log.app.format` | `string` |
| `log.app.keep` | `string` |
| `log.app.rotate` | `string` |
| `log.audit.compress` | `bool` |
| `log.audit.enabled` | `bool` |
| `log.audit.filename` | `string` |
| `log.audit.format` | `string` |
| `log.audit.group` | `string` |
| `log.audit.keep` | `string` |
| `log.audit.rotate` | `string` |
| `log.auth.custom` | `string` |
| `log.auth.filename` | `string` |
| `log.auth.format` | `string` |
| `log.auth.keep` | `string` |
| `log.auth.rotate` | `string` |
| `log.debug.custom` | `string` |
| `log.debug.enabled` | `bool` |
| `log.debug.filename` | `string` |
| `log.debug.format` | `string` |
| `log.debug.keep` | `string` |
| `log.debug.rotate` | `string` |
| `log.error.custom` | `string` |
| `log.error.filename` | `string` |
| `log.error.format` | `string` |
| `log.error.keep` | `string` |
| `log.error.rotate` | `string` |
| `log.level` | `string` |
| `log.security.custom` | `string` |
| `log.security.filename` | `string` |
| `log.security.format` | `string` |
| `log.security.keep` | `string` |
| `log.security.rotate` | `string` |
| `log.server.custom` | `string` |
| `log.server.filename` | `string` |
| `log.server.format` | `string` |
| `log.server.keep` | `string` |
| `log.server.rotate` | `string` |
| `metrics.auth.allow_unauthenticated` | `bool` |
| `metrics.grafana.token` | `string` |
| `metrics.loki.token.pull` | `string` |
| `metrics.loki.token.push` | `string` |
| `metrics.loki.username` | `string` |
| `metrics.loki.password` | `string` |
| `metrics.prometheus.token` | `string` |
| `metrics.duration_buckets[*]` | `[]float64` |
| `metrics.enabled` | `bool` |
| `metrics.include_runtime` | `bool` |
| `metrics.include_system` | `bool` |
| `metrics.loki.max_age` | `string` |
| `metrics.loki.max_entries` | `int` |
| `metrics.loki.url` | `string` |
| `metrics.loki.enabled` | `bool` |
| `metrics.loki.debug` | `bool` |
| `metrics.loki.tenant` | `string` |
| `metrics.loki.environment` | `string` |
| `metrics.root.enabled` | `bool` |
| `metrics.size_buckets[*]` | `[]float64` |
| `server.mode` | `string` |
| `notify.database_error.check_interval` | `string` |
| `notify.database_error.enabled` | `bool` |
| `notify.database_error.failures` | `int` |
| `notify.database_error.repeat` | `string` |
| `notify.disk_low.check_interval` | `string` |
| `notify.disk_low.enabled` | `bool` |
| `notify.disk_low.repeat` | `string` |
| `notify.disk_low.threshold_percent` | `int` |
| `notify.email.events.backup_complete` | `bool` |
| `notify.email.events.backup_failed` | `bool` |
| `notify.email.events.database_error` | `bool` |
| `notify.email.events.disk_low` | `bool` |
| `notify.email.events.scheduler_error` | `bool` |
| `notify.email.events.security_alert` | `bool` |
| `notify.email.events.shutdown` | `bool` |
| `notify.email.events.ssl_expiring` | `bool` |
| `notify.email.events.ssl_renewal_failed` | `bool` |
| `notify.email.events.ssl_renewed` | `bool` |
| `notify.email.events.startup` | `bool` |
| `notify.email.events.update_available` | `bool` |
| `notify.email.events.update_failed` | `bool` |
| `notify.email.events.update_installed` | `bool` |
| `notify.email.events.update_staged` | `bool` |
| `notify.email.from.email` | `string` |
| `notify.email.from.name` | `string` |
| `notify.email.reply_to` | `string` |
| `notify.email.smtp.host` | `string` |
| `notify.email.smtp.password` | `string` |
| `notify.email.smtp.port` | `int` |
| `notify.email.smtp.tls` | `string` |
| `notify.email.smtp.username` | `string` |
| `notify.webui.duration` | `int` |
| `notify.webui.position` | `string` |
| `page.{key}` | `dynamic page setting` |
| `server.port` | `string` |
| `privacy.consent.buttons.accept` | `string` |
| `privacy.consent.buttons.decline` | `string` |
| `privacy.consent.message` | `string` |
| `privacy.consent.message_if_sold` | `string` |
| `privacy.consent.policy.text` | `string` |
| `privacy.consent.policy.url` | `string` |
| `privacy.consent.policy.version` | `string` |
| `privacy.consent.preferences_text` | `string` |
| `privacy.consent.show_preferences` | `bool` |
| `privacy.consent.show_until_acknowledged` | `bool` |
| `web.announcements.enabled` | `bool` |
| `web.announcements.messages[].id` | `string` (1–64 letters, digits, underscores, or hyphens) |
| `web.announcements.messages[].type` | `info`, `warning`, `error`, or `success` |
| `web.announcements.messages[].title` | `string` |
| `web.announcements.messages[].message` | `string` |
| `web.announcements.messages[].start`, `web.announcements.messages[].end` | RFC 3339 timestamp, optional |
| `web.announcements.messages[].dismissible` | `bool` |
| `privacy.cookies.analytics.description` | `string` |
| `privacy.cookies.analytics.description_suffix_not_sold` | `string` |
| `privacy.cookies.analytics.description_suffix_sold` | `string` |
| `privacy.cookies.analytics.enabled` | `bool` |
| `privacy.cookies.essential.description` | `string` |
| `privacy.cookies.essential.enabled` | `bool` |
| `privacy.cookies.preferences.description` | `string` |
| `privacy.cookies.preferences.enabled` | `bool` |
| `privacy.data.sharing.condition` | `string` |
| `privacy.data.sharing.data` | `string` |
| `privacy.data.sharing.when` | `string` |
| `privacy.data.sold` | `bool` |
| `privacy.data.stored_on_server` | `bool` |
| `privacy.retention.deletion_available` | `bool` (default `true`) |
| `privacy.retention.export_available` | `bool` (default `true`) |
| `privacy.retention.period` | `string` or language map (`en`, `es`, `fr`, `de`, `it`, `ar`, `zh`, `ja`, optional `default`) |
| `privacy.third_party.services.data_sent` | `string` |
| `privacy.third_party.services.name` | `string` |
| `privacy.third_party.services.policy_url` | `string` |
| `privacy.third_party.services.purpose` | `string` |
| `limit.auth_failures.requests` | `int` |
| `limit.auth_failures.window` | `int` |
| `limit.global_burst` | `int` |
| `limit.health.requests` | `int` |
| `limit.health.window` | `int` |
| `limit.read.requests` | `int` |
| `limit.read.window` | `int` |
| `limit.strict.requests` | `int` |
| `limit.strict.window` | `int` |
| `limit.write.requests` | `int` |
| `limit.write.window` | `int` |
| `restore.max_archive_size` | `string` |
| `restore.max_expanded_size` | `string` |
| `restore.max_file_size` | `string` |
| `restore.max_files` | `int` |
| `restore.max_ratio` | `int64` |
| `scheduler.backoff` | `string` |
| `scheduler.catch_up_window` | `string` |
| `scheduler.max_retries` | `int` |
| `scheduler.retry_delay` | `string` |
| `scheduler.tasks.{key}.retry_delay` | `string` |
| `scheduler.tasks.{key}.schedule` | `string` |
| `scheduler.timezone` | `string` |
| `security.abuse_detection.auto_alert` | `bool` |
| `security.abuse_detection.auto_block_ip` | `bool` |
| `security.abuse_detection.request_flood.block_duration` | `time.Duration` |
| `security.abuse_detection.request_flood.multiplier` | `int` |
| `security.abuse_detection.request_flood.window` | `time.Duration` |
| `security.blocklists.enabled` | `bool` |
| `security.blocklists.extra_sources.enabled` | `bool` |
| `security.blocklists.extra_sources.id` | `string` |
| `security.blocklists.extra_sources.type` | `string` |
| `security.blocklists.extra_sources.url` | `string` |
| `security.encryption_key` | `string` |
| `security.encryption_key_version` | `int` |
| `security.reports.retention_days` | `int` |
| `ssl.cert` | `string` |
| `ssl.cert_path` | `string` |
| `ssl.enabled` | `bool` |
| `ssl.key` | `string` |
| `ssl.letsencrypt.challenge` | `string` |
| `ssl.letsencrypt.dns_credentials.{key}` | `map value` |
| `ssl.letsencrypt.dns_provider` | `string` |
| `ssl.letsencrypt.email` | `string` |
| `ssl.letsencrypt.enabled` | `bool` |
| `server.token` | `string` |
| `token.cookie_max_age` | `string` |
| `token.idle_purge_days` | `int` |
| `token.max_linked` | `int` |
| `tor.bandwidth_burst` | `string` |
| `tor.bandwidth_rate` | `string` |
| `tor.binary` | `string` |
| `tor.bootstrap_timeout` | `int` |
| `tor.circuit_timeout` | `int` |
| `tor.close_circuit_on_stream_limit` | `bool` |
| `tor.expose` | `bool` |
| `tor.max_circuits` | `int` |
| `tor.max_monthly_bandwidth` | `string` |
| `tor.max_streams_per_circuit` | `int` |
| `tor.num_intro_points` | `int` |
| `tor.safe_logging` | `bool` |
| `tor.use_network` | `bool` |
| `tor.virtual_port` | `int` |
| `tracking.id` | `string` |
| `tracking.type` | `string` |
| `tracking.url` | `string` |
| `proxy.additional[*]` | `[]string` |
| `proxy.client_ip_header` | `string` (`auto` or a supported proxy client-IP header) |
| `update.auto_install` | `bool` |
| `update.branch` | `string` |
| `update.cli_min_version` | `string` |
| `update.defer_days` | `int` |
| `web.cors.allowed_origins[*]` | `[]string` |
| `web.csp.connect_src_extra` | `string` |
| `web.csp.connect_src_override` | `string` |
| `web.csp.default_src_override` | `string` |
| `web.csp.enabled` | `bool` |
| `web.csp.font_src_extra` | `string` |
| `web.csp.font_src_override` | `string` |
| `web.csp.form_action_extra` | `string` |
| `web.csp.form_action_override` | `string` |
| `web.csp.frame_src_extra` | `string` |
| `web.csp.frame_src_override` | `string` |
| `web.csp.img_src_extra` | `string` |
| `web.csp.img_src_override` | `string` |
| `web.csp.mode` | `string` |
| `web.csp.reports_enabled` | `bool` |
| `web.csp.reports_sample_rate` | `float64` |
| `web.csp.script_src_extra` | `string` |
| `web.csp.script_src_override` | `string` |
| `web.csp.style_src_extra` | `string` |
| `web.csp.style_src_override` | `string` |
| `web.headers.clear_site_data.execution_contexts` | `bool` |
| `web.headers.clear_site_data.on_consent_withdrawal` | `bool` |
| `web.headers.clear_site_data.on_token_revocation` | `bool` |
| `web.headers.coep` | `string` |
| `web.headers.coop` | `string` |
| `web.headers.corp` | `string` |
| `web.headers.cross_domain_policies` | `string` |
| `web.headers.dns_prefetch_control` | `string` |
| `web.headers.honor_dnt` | `bool` |
| `web.headers.honor_sec_gpc` | `bool` |
| `web.headers.nel.enabled` | `bool` |
| `web.headers.nel.include_subdomains` | `bool` |
| `web.headers.nel.max_age_seconds` | `int` |
| `web.headers.nel.sample_rate` | `float64` |
| `web.headers.origin_agent_cluster` | `bool` |
| `web.headers.referrer_policy` | `string` |
| `web.headers.sec_fetch_validation` | `bool` |
| `web.headers.server_timing_in_debug_only` | `bool` |
| `web.hsts.enabled` | `bool` |
| `web.hsts.include_subdomains` | `bool` |
| `web.hsts.max_age_seconds` | `int` |
| `web.hsts.preload` | `bool` |
| `web.llms.custom_sections[*]` | `[]any` |
| `web.llms.include_endpoints` | `bool` |
| `web.llms.include_schemas` | `bool` |
| `web.reports.rate_limit_per_ip_burst` | `int` |
| `web.reports.rate_limit_per_minute` | `int` |
| `web.robots.allow[*]` | `[]string` |
| `web.robots.deny[*]` | `[]string` |
| `web.security.contact` | `string` |
| `web.security.expires` | `time.Time` |
| `web.security.keyservers[*]` | `[]string` |
| `web.security.policy` | `string` |
| `web.security.publish_pgp_key` | `bool` |
| `web.security.report_url` | `string` |
| `web.ui.favicon` | `string` |
| `web.ui.logo` | `string` |
| `web.ui.theme` | `string` |
