# AI Assistant Rules (PART 0, 1, 33)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never edit `AI.md`; it is the read-only implementation source of truth.
- Never guess missing product behavior or change `IDEA.md` project variables without confirmation.
- Never expose secrets, credentials, internal paths, stack traces, or private data in responses, logs, or docs.
- Never bypass security controls to improve usability; solve usability with clear defaults and accessible interfaces.
- Never add AI attribution, generated-by notices, or co-author trailers.
- Never run host-affecting operations outside the isolation required by AI.md PART 0.

## CRITICAL - ALWAYS DO
- Before every change, inventory the whole relevant topic across code, tests, configuration, and documentation; search for related implementations and read all relevant AI.md PARTs.
- Follow the mapped `.claude/rules/*.md` summary and check it against the full relevant AI.md PART.
- Read files and search for existing implementations before editing or adding code.
- Keep implementation, translations, README, API references, and user docs synchronized.
- Translate all human-readable application strings through the shared i18n system.
- Follow project TODO tracking rules; reserve shared `TODO.API.md` for verified AI.md defects only.
- Preserve the required commit and verification workflows in AI.md and repository instructions.

## Key Rules Summary
- AI.md defines HOW; IDEA.md defines product intent. Neither existing code nor stale audit/TODO reports override them.
- Implement the required server and companion CLI; api has no user accounts, and owners are credential-only identities.
- Keep core server-rendered functions usable without JavaScript; the UI must be mobile-first, accessible, and translated.
- Follow Parts 0–6 in order for session rules, licensing, project structure, OS paths, configuration, and application modes.
- Ask only when a required behavior is genuinely absent or materially ambiguous after checking the spec and repository.
- Treat IDEA.md as the product source; PART 33 defines its required WHAT/HOW boundary.

For complete details, see AI.md PART 0, 1, 33
