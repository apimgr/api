# Makefile Rules (PART 25)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never add Makefile commands to CI; workflows use explicit toolchain commands.
- Never add targets outside the exact set permitted by PART 25.
- Never make `clean` perform builds or delete user data.
- Never publish releases or tags from local Makefile release builds.

## CRITICAL - ALWAYS DO
- Keep the six targets exactly as specified: `build`, `test`, `release`, `docker`, `clean`, and `help`.
- Make `help` the default target and have it list the supported targets.
- Keep `test` as the required local quality gate and preserve its prescribed order and coverage/binary checks.
- Keep generated artifacts in the specified output directories and clean only the allowed build outputs.

## Key Rules Summary
- PART 25 defines local development targets, output locations, version handling, and artifact behavior.
- CI/CD is governed by PART 27 and must not invoke Makefile targets.

For complete details, see AI.md PART 25
