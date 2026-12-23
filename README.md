# API — Universal API Toolkit

[![CI](https://github.com/apimgr/api/actions/workflows/ci.yml/badge.svg)](https://github.com/apimgr/api/actions/workflows/ci.yml)
[![Docs](https://img.shields.io/badge/docs-GitHub%20Pages-blue)](https://apimgr.github.io/api/)
[![Release](https://img.shields.io/github/v/release/apimgr/api)](https://github.com/apimgr/api/releases)
[![License](https://img.shields.io/github/license/apimgr/api)](LICENSE.md)

## About

API is a self-hosted utility service with a server-rendered web interface, a versioned REST API, GraphQL, and a companion command-line client.

## Features

- Text, cryptography (SHA-256/384/512 hashing, HMAC-SHA-256, and TOTP), conversion, date and time, generators, validators, math, and developer utilities
- Parsing, network, geolocation, weather, image, language, research, Docker, testing, and entertainment tools
- Mobile-first server-rendered pages with dark, light, and system themes, accessible controls, and core workflows that work without JavaScript
- Installable browser app with cached offline pages and setup guidance at `/server/help`
- Machine-readable REST, OpenAPI, and GraphQL interfaces
- Eight interface locales: English, Spanish, French, German, Italian, Arabic, Chinese, and Japanese
- Anonymous credential-based ownership for resources that need an owner; no user accounts or login
- Browser owner-token management at `/server/preferences/tokens`, with a returning-owner preferences menu, an HttpOnly project-specific cookie, and JavaScript-free forms
- Guest cookie consent and privacy controls, a configured data-protection contact page, and dismissible operator announcements
- Configuration-driven health, security disclosure with conditional Web Key Directory publication, localization, scheduling, backup, update, Tor support, and optional I2P eepsites
- Backup restoration enforces configurable archive, expanded-size, file-count, per-file, compression-ratio, path, and permission limits
- Explicitly enabled, operator-token-protected runtime diagnostics and profiling
- The `api-cli` client for command-line and terminal use

## Production

### Docker Compose

Copy the production Compose file into a deployment directory so its relative `./volumes/` mounts keep runtime data outside the source checkout:

```bash
mkdir -p "$HOME/api-deployment"
cp docker/docker-compose.yml "$HOME/api-deployment/compose.yml"
cd "$HOME/api-deployment"
docker compose -f compose.yml up -d
```

The stack publishes HTTP on `172.17.0.1:64580`, persists configuration and data under `$HOME/api-deployment/volumes/`, and starts Valkey for caching. Open `http://172.17.0.1:64580/` from the host. See [Installation](https://apimgr.github.io/api/installation/) for upgrades and other deployment options.

### Binary

Download the server binary for your operating system and architecture from [GitHub Releases](https://github.com/apimgr/api/releases). The release also includes `api-cli` binaries.

```bash
curl -q -LSsf -O https://github.com/apimgr/api/releases/latest/download/api-linux-amd64
chmod +x api-linux-amd64
./api-linux-amd64 --help
```

The server chooses its configuration, data, and log directories according to the operating system. When it resolves a safe startup origin, the banner shows that URL and the Swagger and GraphQL links; unresolved URLs are omitted. On the first start that creates `server.token`, the banner includes its one-time disclosure; save the value then. Startup URLs use the server’s own listeners; trusted-proxy scheme observations affect request-time URL resolution only. Request URLs follow the effective listener and proxy settings after a configuration reload. Use `--config`, `--data`, `--log`, and the other directory flags to select explicit locations.

### System Service

On a supported Unix-like host, install the native service from the downloaded binary:

```bash
sudo ./api-linux-amd64 --service --install
```

The command installs, enables, and starts the service using the host's supported service manager. See the [installation guide](https://apimgr.github.io/api/installation/) for platform-specific details and service lifecycle commands.

## Client

Install the `api-cli` binary for your platform from [GitHub Releases](https://github.com/apimgr/api/releases). Configure the target server with `--server` or `server.primary` in the CLI configuration file.

```bash
api-cli --server http://172.17.0.1:64580 raw get /api/v1/text/uuid
api-cli raw request PATCH /api/v1/server/preferences/tokens/TOKEN_ID name=automation
api-cli --help
```

`raw request` supports GET, POST, PUT, PATCH, and DELETE so API operations without a dedicated CLI command remain available. The CLI configuration supports an API version setting; its default is `v1`. The client also provides command groups, output formatting, shell completions, and an interactive terminal interface.

Use `--help` on the server and client, and on service, maintenance, update, and nested maintenance commands, to see the exit codes each command can return. Usage errors return `2`; failed writes of requested standard output return `74`; other documented codes identify invalid input, missing resources, unavailable services, permissions, and configuration failures.

## Configuration

The server reads `server.yml` from its platform-specific configuration directory. Use `api --help` to see supported flags and `api --config DIR` to select a configuration directory. Run `api --maintenance config show` to inspect effective merged settings and their source layers; credential values are masked. `server.mode` selects production, development, or explicit debug mode; debug settings use the top-level `debug.*` section, and `--debug` enables diagnostics for one run. SQLite is the default database. Remote libSQL/Turso, PostgreSQL, MySQL/MariaDB, and SQL Server databases use an always-on local SQLite mirror. If the remote is unreachable, the server serves reads and accepts writes through the mirror, then replays journaled writes and synchronizes the mirror when the remote returns. Tor starts when enabled and the Tor binary is available; operators can inspect and manage it with the authenticated `api --maintenance tor` commands documented in the [CLI reference](https://apimgr.github.io/api/cli/#maintenance-and-updates). Other server settings include the listen address and port, API version, security controls, logging, integrations, and scheduled services.

The client has a separate `cli.yml` file. See the [server configuration reference](https://apimgr.github.io/api/configuration/) and [CLI reference](https://apimgr.github.io/api/cli/).

### Backups

Set `backup.encryption.password` in `secrets.yml` to encrypt scheduled and manual backups. Without it, backups are unencrypted; compliance mode requires encryption. Restoring an encrypted archive prompts for its archive password and a new scheduled-backup password. For non-interactive restore, set `API_BACKUP_PASSWORD` and `API_BACKUP_PASSWORD_NEW`; these values are never accepted as command-line arguments.

## API

The REST API base path is `/api/{api_version}/`; the default version is `v1`. Utility operations are public. Credentials are used for owner-linked and operator-protected features according to the server's credential model.

Routes that require configured Bearer credentials return `401` with a `WWW-Authenticate` realm challenge when credentials are missing; invalid, expired, or revoked credentials identify `invalid_token`. A valid credential without the required scope returns `403` with an `insufficient_scope` challenge. See the [API reference](https://apimgr.github.io/api/api/#owner-and-linked-token-management) for details.

```bash
curl -q -LSsf http://172.17.0.1:64580/api/v1/text/uuid
curl -q -LSsf 'http://172.17.0.1:64580/api/v1/datetime/now?timezone=UTC'
```

Interactive API references are available at `/server/docs/swagger` and `/server/docs/graphql`. The corresponding JSON/OpenAPI and read-only GraphQL endpoints are also available under the versioned API path, with the documented unversioned aliases; GraphQL accepts GET and POST queries, and HEAD follows GET semantics without returning a body.

HTTP GET routes other than WebSocket upgrades also accept HEAD and return the GET status and representation headers, including `Content-Length` when known, without a body. The URL parser API returns a decoded path plus an escaped path that preserves reserved percent-encoded delimiters, and decoded query values alongside the original encoded query string. Large CLI downloads support HTTP byte ranges. Incoming request trailer fields are ignored.

## Other

- [Documentation](https://apimgr.github.io/api/)
- [Installation](https://apimgr.github.io/api/installation/)
- [API reference](https://apimgr.github.io/api/api/)
- [Security model](https://apimgr.github.io/api/security/)
- [Integrations](https://apimgr.github.io/api/integrations/)
- [Translation guide](https://apimgr.github.io/api/translating/)
- [Source code and issue tracker](https://github.com/apimgr/api)

## Development

Build and test inside the project’s Docker-based Go toolchain:

```bash
make build
make test
make release
```

`make build` produces debug server and client binaries for Linux, macOS, Windows, and FreeBSD on AMD64 and ARM64. `make test` runs the toolchain checks, unit tests, and basic binary checks. `make release` creates optimized local release artifacts, checksums, and a source archive; it does not tag or publish. CI/CD handles releases. `make docker` builds and checks the local host-platform image without pushing it. See the [development guide](https://apimgr.github.io/api/development/) before changing code or documentation.

`make test` runs `tests/run_tests.sh` for the basic binary checks as well as the toolchain gate. `tests/incus.sh`, `tests/e2e.sh`, and other extended integration checks are separate, explicit test tiers. The production image runtime-command and Tor health contract is checked after `make docker` and in CI.

To scan Go dependencies for incompatible licenses and refresh the attribution files, run the repository script in the Go toolchain container:

```bash
docker run --rm --no-healthcheck \
  --name "api-$(tr -dc 'a-z0-9' </dev/urandom | head -c8)" \
  -v "$PWD":/app -w /app \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  casjaysdev/go:latest bash scripts/verify-licenses.sh
```

The script checks the shipped Go packages and writes its temporary license report under a project-scoped OS temp directory. It removes that directory when it exits; update `LICENSE.md` from reviewed dependency license changes instead of committing generated reports.

## Disclaimer

This software is provided “as is” without warranty of any kind.

- **No warranty:** The maintainers are not responsible for damages, data loss, or other issues arising from use of this software.
- **Not professional advice:** The software does not provide legal, financial, medical, or other professional advice.
- **Third-party services:** External service providers have separate terms that apply to their use.
- **Security:** The project follows security practices, but no software can be guaranteed free of vulnerabilities.
- **Production use:** Review the configuration and evaluate the service for your environment before deployment.

By using this software, you acknowledge that you have read and understood this disclaimer.

## License

MIT. See [LICENSE.md](LICENSE.md).
