# Buddha-CMS Starter Kits

Pick a starter site instead of building templates from scratch. All starters work out of the box with **zero custom Go code** and keep styling simple through the **1-Rule CSS Guide** (edit `styles/themes/light.css` and `styles/themes/dark.css` in `/admin/css/` — selected automatically by browser/OS `prefers-color-scheme`).

| Starter | Best For | Schemas Included | Custom Lit Widgets | Languages |
| :--- | :--- | :--- | :---: | :---: |
| **[`starters/company/`](company/)** *(Solstice Studio)* | Company, agency, or organization site | `page`, `service`, `article` (+ `contact` form) | None (uses built-in components only) | `en` |
| **[`starters/docs/`](docs/)** *(Atlas Docs)* | Documentation, handbook, or knowledge base | `page`, `guide`, `changelog` (+ `feedback` form) | None (uses built-in components only) | `en` |
| **[`buddha-cms-example`](https://github.com/pjlammertyn/buddha-cms-example)** *(Zenith Medical Center)* | Public org / hospital / full reference site | `page`, `doctor`, `specialism`, `news` (+ 3 forms) | `doctor-schedule`, `cost-simulator` | `en`, `nl` |

## Try Any Starter in One Command

### Option A — 30-Second Docker Demo (zero config, preloaded with `starters/company`)

```sh
docker run --rm -p 127.0.0.1:8080:8080 ghcr.io/pjlammertyn/buddha-cms/demo:latest
```

### Option B — Local Go Run (switch between starters)

```sh
go run ./cmd/cms -site ./starters/company
# or:
go run ./cmd/cms -site ./starters/docs
```

Then open:
- Preview: `http://localhost:8080/`
- CMS Studio: `http://localhost:8080/admin/`

### Option C — Build Static Output

```sh
go run ./cmd/prerender -site ./starters/company -frontend ./frontend/dist -out ./dist -pagefind
```

## Turn a Starter into Your Own Site Repository

1. Copy `starters/company/` or `starters/docs/` into a new Git repository (with `draft` and `live` branches).
2. Update `content/settings.yaml` (site title, URL, accent color) and customize `styles/themes/light.css` / `dark.css`.
3. Add or edit content types in `schemas/*.yaml` — CMS Studio generates the forms, overview directories, and scoped search indexes automatically.
4. When you are ready for production deploys, copy `.github/workflows/prerender-deploy.yml` from [`buddha-cms-example`](https://github.com/pjlammertyn/buddha-cms-example) and scale up to Level 2 or Level 3 in [`../DEPLOY.md`](../DEPLOY.md).
