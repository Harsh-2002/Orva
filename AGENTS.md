# Orva website

This branch contains the Astro website and its GitHub Pages deployment.
The Orva server, dashboard, CLI, and runtimes live on `main`.

- [README.md](README.md) describes the site layout, design, and local workflow.
- [Landing page](src/pages/index.astro) explains what Orva offers. Put setup
  details, limitations, and troubleshooting in [the docs](src/pages/docs.astro).
- [Claim checks](scripts/check-claims.mjs) verify website claims against `main`.
  Check product claims against the source before publishing them.
- [Pages workflow](.github/workflows/deploy.yml) pins the build toolchain and
  deploys the static site.

Use Node.js 22 to match CI. Run `npm ci`, `npm run lint`, and `npm run build`
from the branch root. Preview under `/Orva/`, the configured GitHub Pages base
path. Link to the latest release rather than pinning a dated release URL.
