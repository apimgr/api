# Binary Requirements Rules (PART 7, 8, 32)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never enable CGO for the default server or CLI binaries.
- Never embed security databases that the specification requires to be downloaded and maintained under the data directory.
- Never hand-roll the server's primary flag parser or add forbidden display-mode flags to the CLI.
- Never store the global `server.token` in the owner-token table or plaintext outside its canonical config storage.
- Never accept cookie-based authentication on API routes; management-form cookie fallback is limited to the explicitly specified plain POST routes.
- Never expose loopback/wildcard bind addresses as user-facing URLs or build URLs from unescaped input.

## CRITICAL - ALWAYS DO
- Ship the required self-contained server and companion CLI binaries with embedded templates, static assets, and translations.
- Use the startup sequence, signal handling, PID safety, privilege handling, and config reload behavior specified in PARTs 7 and 8.
- Use shared display, URL, terminal, version, and boolean utilities instead of duplicating behavior.
- Provide `--shell completions` and `--shell init` for the documented shells and use the specified usage exit behavior for unsupported completions.
- Keep CLI runtime files in the invoking user's profile/XDG paths with restrictive permissions.
- Hash owner tokens before storage and show newly generated tokens only once.
- Keep the default client GUI-free: map detected GUI availability to TUI when interactive, while explicit `display.mode: gui` reports `gui_unavailable`.
- Use the current `charm.land` Bubble Tea, Bubbles, and Lip Gloss v2 modules for the TUI.

## Key Rules Summary
- The client binary is required and named `{project_name}-cli`; server and CLI are built as static binaries.
- Server CLI options, startup order, directory defaults, signal behavior, and user-facing URLs are specified in PARTs 7 and 8.
- Owner identity is credential-only; JSON uses `owner_token`, while browser storage uses the exact cookie/local-storage key format specified by AI.md and IDEA.md.

For complete details, see AI.md PART 7, 8, 32
