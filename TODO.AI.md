# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Configuration and session-rule alignment

- [ ] Migrate configuration loading, defaults, writes, and documentation to AI.md PART 5's canonical top-level sections and `server.d/` lifecycle; preserve legacy settings through the specified in-place migrations.
- [ ] Regenerate the remaining `.claude/rules/*.md` summaries from their assigned current AI.md PARTs; AI.md is newer than the rule set.
- [ ] Resolve the verified API route drift reported by `TestAPIRouteContractDrift`: AI.md lists `GET /api/v1/homepage`, `GET /api/v1/server/healthz.txt`, and `POST /server/announcements/dismiss`, which are absent from the registered route inventory.
