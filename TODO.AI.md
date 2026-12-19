# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Owner follow-ups

- [ ] docs host not configured: enable Read the Docs or GitHub Pages and verify its URL answers before adding the README badge and published documentation links.
- [ ] Complete the AI.md PART 14 clause map for every RFC named in IDEA.md's HTTP protocol scope, including normative references. `IDEA.md` records current test evidence and exclusions. Remaining repository-grounded gaps to resolve:
  - RFC 9110 §7.2 only tests missing and duplicate Host fields; §9.3.2 route-wide HEAD tests do not compare product-state snapshots for every route; §10.2.1 tests only selected routes and do not verify the full Allow/CORS method matrix.
  - RFC 9110 §12.5 tests representative negotiation only; add q-value, wildcard, q=0, tie, malformed-field, and applicable 406 coverage. §§13.1.2 and 13.2.2 now have explicit If-Unmodified-Since failure, strong/list If-Match, and precondition ordering tests; complete wildcard If-Match and additional validator precedence cases remain.
  - RFC 9110 §§14, 15.3.7, and 15.4.5 now cover suffix/open-ended/multiple ranges, malformed-range ignore, unsatisfiable 416 with `Content-Range: bytes */length`, and If-Range match/mismatch. More validator/range precedence cases remain.
  - RFC 9111 §§5.2 and 5.2.2.1 need response-directive syntax and behavior tests across route classes; cache-recipient storage/reuse and proxy behavior remain excluded for this origin server.
  - RFC 9112 §2.1 and §§3.2, 5.1, 5.2, 6.1, 6.3, and 7.1 now cover same-value duplicate Content-Length, malformed transfer coding/chunk syntax, and incomplete body rejection; broader request-target/line/field syntax and persistence/framing coverage remain.
  - RFC 9113 needs tests against the configured TLS listener and required pseudo-field, TE, connection-field, stream-error, and HPACK limit behavior; HTTP/2 frame/settings coverage is currently narrow. H2C and HTTP/3 remain explicit exclusions.
  - RFC 3986 now covers malformed percent escapes, reserved/unreserved normalization, IPv6 literals and reg-name hosts, port cases, Unicode/query delimiters, and traversal rejection; complete dot-segment normalization remains. Base-URI relative-reference resolution remains excluded.
  - IDEA.md's normative-reference list needs a role-to-section/MUST mapping or a specific non-goal reason for every excluded reference, including content codings, language tags, HPACK, ALPN, TLS PKI/identity, cookies, and TCP.
  - Verify each requirement against AI.md PART 14 and the normative RFC text. Add section-named conformance tests or precise IDEA.md non-goal rows before closing this item.
- [ ] Resolve the AI.md conflict over libSQL TLS file support with user direction; retain the implemented system-trust-only behavior until the spec is clarified.
- [ ] Ask before changing the contradictory URL-scheme wording in AI.md; until then, retain the later persisted-scheme behavior and track the contradiction in `AUDIT.AI.md`.
