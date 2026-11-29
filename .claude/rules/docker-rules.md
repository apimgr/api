# Docker Rules (PART 26)

⚠️ **These rules are NON-NEGOTIABLE. Violations are bugs.** ⚠️

## CRITICAL - NEVER DO
- Never place Dockerfiles or compose files in the repository root; keep them under `docker/`.
- Never bake runtime configuration, secrets, or an implicit development mode into the production image.
- Never replace the specified entrypoint/init/signal contract or leave the application running as root after setup.
- Never require a `.env` file for the stack to start.
- Never use production/development compose files for automated AI testing.
- Never mount runtime data into the source tree during automated testing.

## CRITICAL - ALWAYS DO
- Use the specified multi-stage build, required final-image packages, `tini`, and `docker/rootfs/` overlay.
- Keep the production image defaults distinct from explicit development/test compose settings.
- Provide the required image command and service health checks, including the documented overlay health behavior.
- Keep compose logging, network/resource naming, ports, and volume layout aligned with PART 26.
- Run automated compose testing only through the permitted test workflow and isolated temporary runtime paths.

## Key Rules Summary
- Docker build context is the project root, with the Dockerfile selected from `docker/`.
- The final image must satisfy the required package contract, including Tor/I2P packages even when overlay exposure is disabled.
- Production runtime configuration and data live in their configured mounts, not in the image or repository.

For complete details, see AI.md PART 26
