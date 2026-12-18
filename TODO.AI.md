# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Configuration and session-rule alignment

- [ ] Recheck and regenerate all 13 `.claude/rules/*.md` files against their mapped AI.md PARTs.
- [ ] Finish AI.md PART 5 legacy DNS migration: audit every `Legacy Keys` row against implementation and add the provider-alias conflict rule, encrypted credential JSON migration, provider validation, collision handling, and degraded health reporting. Preserve failed/conflicting inputs and byte-for-byte `.bak` copies, and add coverage for the remaining rows.
- [ ] Implement AI.md PART 11 remote log sinks: bounded asynchronous Loki and RFC 5424 syslog delivery, per-sink debug switches, TLS file configuration, and validation of the full Loki push URL.
