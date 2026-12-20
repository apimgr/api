# Future External Provider Changes

- [ ] [Datamuse's API page](https://datamuse.com/api/) says an API key becomes required on 2027-02-01. Before that date, confirm the provider policy and add an encrypted operator-configured key or replace the dependency; the current thesaurus client sends no key.

## Owner follow-ups

- [ ] docs host not configured: enable Read the Docs or GitHub Pages and verify its URL answers before adding the README badge and published documentation links.
- [ ] Complete the AI.md PART 14 clause map for every RFC named in IDEA.md's HTTP protocol scope, including normative references. `IDEA.md` records current test evidence and exclusions. Remaining repository-grounded gaps to resolve:
  - RFC 9110 §9.3.2 route-wide HEAD tests do not compare product-state snapshots for every route.
  - RFC 9110 §12.5 now tests parsed exact media types, parameters, q-values, q=0, wildcard and substring rejection, malformed ranges, multiple fields, and fixed project priority; negotiable API routes never return 406 per AI.md. §§13.1.1, 13.1.2 and 13.2.2 cover strong/list/wildcard If-Match, weak/list/wildcard If-None-Match, If-Unmodified-Since, If-Modified-Since, and precondition ordering.
  - RFC 9110 §§14, 15.3.7, and 15.4.5 now cover suffix/open-ended/multiple ranges, malformed-range ignore, unsatisfiable 416 with `Content-Range: bytes */length`, and If-Range date/strong/weak entity-tag behavior. §13.2.2 tests conditional preconditions before range handling. Broader validator and range edge cases remain.
  - RFC 9112 §2.1 and §§3.2, 5.1, 5.2, 6.1, 6.3, 7.1, and 9.3 now cover same-value duplicate Content-Length, malformed relative/percent-escaped/space-containing request targets, malformed transfer coding/chunk syntax, incomplete body rejection, persistent HTTP/1.1 connection reuse, and `Connection: close`; broader request-line/field syntax and framing coverage remain.
  - RFC 9113 now tests the configured TLS listener and ALPN, field-name casing, TE trailers, connection-specific request/response fields, and pseudo-field order, presence, and uniqueness. Stream-error and HPACK limits, and broader frame/settings coverage remain. H2C and HTTP/3 remain explicit exclusions.
  - RFC 3986 now covers malformed percent escapes, reserved/unreserved normalization, IPv6 literals and reg-name hosts, port cases, Unicode/query delimiters, and traversal rejection. RFC 3986 §5.2.4 is documented as a non-goal because the product does not resolve relative references against a base URI.
  - IDEA.md's normative-reference list needs a role-to-section/MUST mapping or a specific non-goal reason for every excluded reference, including content codings, language tags, HPACK, ALPN, TLS PKI/identity, cookies, and TCP.
  - Verify each requirement against AI.md PART 14 and the normative RFC text. Add section-named conformance tests or precise IDEA.md non-goal rows before closing this item.
- [ ] Ask before changing the contradictory URL-scheme wording in AI.md; until then, retain the later persisted-scheme behavior and track the contradiction in `AUDIT.AI.md`.
