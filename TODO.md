# TODO

## Before Going Public

- [ ] Make GHCR container images (`ghcr.io/pjlammertyn/buddha-cms/*`, including `prerender`) public in GitHub Package Settings (`Change package visibility` → **Public**).
- [ ] Clean up temporary private-package access: remove the **Manage Actions access** grant for `pjlammertyn/buddha-cms-example` (and delete the `GHCR_TOKEN` repository secret if configured).
- [ ] Revert the temporary private-GHCR auth changes in `site/.github/workflows/prerender-deploy.yml` (`pjlammertyn/buddha-cms-example`):
  - Remove `packages: read` from top-level `permissions:` (keep `contents: read`) and from `deploy_github_pages`'s `permissions:`.
  - Remove the `Log in to GitHub Container Registry` (`docker/login-action@v4`) step from all 7 Docker-using jobs:
    - `validate`
    - `deploy_github_pages`
    - `step1_build_and_upload_frontend`
    - `step2_prerender_html_and_forms`
    - `step4_prerender_pagefind`
    - `step5_prerender_rag`
    - `cleanup_old_assets`
- [ ] Re-run `site/.github/workflows/prerender-deploy.yml` to confirm anonymous `docker pull` succeeds, then remove this section (or delete `TODO.md`).
