# Project Structure Rules (PART 2, 3, 4)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never edit AI.md or overwrite IDEA.md project variables without user confirmation.
- Never hardcode project identity where the documented variable-resolution order applies.
- Never place application source outside `src/`, Docker definitions outside `docker/`, or ReadTheDocs content outside `docs/`.
- Never mix configuration, managed data, logs, cache, and backups; use the OS-specific paths and directory roles from PART 4.
- Never commit runtime data, credentials, generated runtime configuration, or build artifacts.
- Never exclude `.claude/`, `.aider/`, or `.ai/` from version control when the spec requires those project instruction files to be committed.

## CRITICAL - ALWAYS DO
- Keep `LICENSE.md` and its third-party attributions synchronized with dependencies.
- Resolve project variables in the order specified by IDEA.md, then repository remote, then path fallback.
- Keep source in `src/`, Docker files in `docker/`, and MkDocs/ReadTheDocs materials in `docs/`.
- Keep the required `.claude/rules/` set synchronized with its assigned AI.md PARTs.
- Resolve filesystem paths from the repository root or executable location, never an assumed working directory.

## Key Rules Summary
- Project identity is `api` under organization `apimgr`; consult IDEA.md for authoritative variables and business logic.
- `server.yml` is the canonical server configuration filename; OS-specific locations and runtime directory layout are defined in PART 4.
- Project structure, license requirements, dependency constraints, and path behavior are defined by AI.md PARTs 2–4.

For complete details, see AI.md PART 2, 3, 4
