# Testing & Docs Rules (PART 28, 29, 30)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never run project tests, builds, formatters, or linters directly on the host when the project requires its Docker toolchain.
- Never put runtime/test data in the source tree; use the project-scoped OS temp directory rules.
- Never run production or development compose configurations for automated AI testing.
- Never put non-documentation files in `docs/`, which is reserved for ReadTheDocs/MkDocs content.
- Never hardcode human-readable application strings or ship untranslated locale keys.
- Never ship inaccessible UI or omit required language/theme support.

## CRITICAL - ALWAYS DO
- Follow the two-phase test strategy and exact gate scope defined in PART 28 and the repository testing rules.
- Regenerate committed Swagger source during `make test` as required by PART 28.
- Keep the required documentation pages current and describe the shipped browser, CLI, API, configuration, and enabled integrations.
- Keep translations complete across supported locales and validate key parity at build time.
- Use the required language fallback, plural rules, and RTL behavior.
- Meet WCAG 2.1 AA accessibility, keyboard, focus, and screen-reader requirements in all server pages.
- Keep docs describing actual public discovery/security endpoints and return behavior for unknown well-known paths.

## Key Rules Summary
- ReadTheDocs uses MkDocs Material with dark/light/auto theme behavior; required docs and theme assets are specified in PART 29.
- All human-readable output uses the shared i18n system; supported languages and locale registry are defined in PART 30.
- Runtime/test writes belong under a project-scoped temporary directory; generated source exceptions are explicitly listed in PART 28.

For complete details, see AI.md PART 28, 29, 30
