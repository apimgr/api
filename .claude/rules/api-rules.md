# API Rules (PART 13, 14, 15)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never hardcode the API version; use the shared API path/version source.
- Never create routes with singular nouns, verbs, mixed case, underscores, or trailing slashes where the route contract forbids them.
- Never return a bare root JSON array or endpoint-specific ad hoc error envelope.
- Never expose internal operations in public discovery/specification surfaces.
- Never manually edit generated Swagger/OpenAPI artifacts.
- Never partially implement an RFC protocol that the product exposes as that protocol.

## CRITICAL - ALWAYS DO
- Version API routes and use the canonical route, response, pagination, and content-negotiation contracts.
- Keep route inventory, registered routes, generated OpenAPI, GraphQL, and docs in sync.
- Keep frontend routes paired with API features and usable without JavaScript for core tasks.
- Mount required aliases directly to their canonical handlers where specified; do not replace them with redirects.
- Follow the specified token-authentication rules and keep health/discovery output public-safe.
- Report normalized database family/locality in health output, and include localized `degraded_reasons` only when a non-component issue makes status degraded.
- Follow certificate lookup, URL generation, default-port stripping, and overlay URL rules.

## Key Rules Summary
- REST, generated OpenAPI, and query-only GraphQL behavior are defined in PARTs 13–14.
- Health/versioning, content negotiation, and API routing conventions are detailed in PARTs 13–14.
- SSL/TLS, certificate acquisition, and renewal behavior are defined in PART 15.

For complete details, see AI.md PART 13, 14, 15
