# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Configuration and session-rule alignment

- [ ] Finish AI.md PART 5 legacy DNS migration: audit every `Legacy Keys` row against implementation and add the provider-alias conflict rule, encrypted credential JSON migration, provider validation, collision handling, and degraded health reporting. Preserve failed/conflicting inputs and byte-for-byte `.bak` copies, and add coverage for the remaining rows.
- [ ] Add the required homepage contract to `IDEA.md` after its product content is approved, then render each declared homepage section and component. The current homepage uses the specified empty-content fallback because `IDEA.md` has no `### Homepage` section.
