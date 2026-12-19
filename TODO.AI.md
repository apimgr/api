# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Owner follow-ups

- [ ] docs host not configured: enable Read the Docs or GitHub Pages and verify its URL answers before adding the README badge and published documentation links.
- [ ] Complete the AI.md PART 14 clause map for every RFC named in IDEA.md's HTTP protocol scope, including normative references. `IDEA.md` records the current test evidence and exclusions, including route-wide HEAD status/metadata/body checks, selected stateful HEAD cases, conditional/range responses, HTTP/1.1 framing, HTTP/2 field validation, and URI parsing. Remaining work: inventory every relevant MUST clause group and add section-named tests or explicit non-goal rows for all gaps. Extend stateful HEAD regressions to every enabled GET route whose successful GET can mutate product state after credentials or inputs are supplied. Verify each assertion against PART 14 before closing this item.
- [ ] Resolve the AI.md conflict over libSQL TLS file support with user direction; retain the implemented system-trust-only behavior until the spec is clarified.
- [ ] Ask before changing the contradictory URL-scheme wording in AI.md; until then, retain the later persisted-scheme behavior and track the contradiction in `AUDIT.AI.md`.
