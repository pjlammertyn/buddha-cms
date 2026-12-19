---
lang: en
url: /guides/styling-and-themes
title: "Styling & Themes"
category: Operations
order: "03"
summary: "Follow the 1-Rule CSS Guide to rebrand your documentation site in minutes."
---

Keep theming simple:

1. **Edit `styles/themes/light.css`** for shared layout and the light palette (`--primary`, `--primary-hover`, `--accent-bg`, `--accent-border`, fonts, and spacing).
2. **Edit `styles/themes/dark.css`** for dark-mode overrides, applied automatically via browser/OS `prefers-color-scheme: dark`.
3. Only add component `.css` files if you create a brand-new component under `components/`.

:::component:form
form_id: feedback
:::
