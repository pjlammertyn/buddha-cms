---
lang: en
url: /guides/styling-and-themes
title: "Styling & Themes"
category: Operations
order: "03"
summary: "Follow the 1-Rule CSS Guide to rebrand your documentation site in minutes."
---

Keep theming simple:

1. **Edit `styles/custom.css`** for brand colors (`--primary`, `--primary-hover`, `--accent-bg`, `--accent-border`), fonts, and spacing overrides.
2. **Leave `styles/themes/light.css` and `dark.css` untouched** so pulling future starter updates never causes merge conflicts.
3. Only add component `.css` files if you create a brand-new component under `components/`.

:::component:form
form_id: feedback
:::
