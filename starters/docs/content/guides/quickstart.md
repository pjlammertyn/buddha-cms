---
lang: en
url: /guides/quickstart
title: "Quickstart"
category: Getting Started
order: "01"
summary: "Start your documentation site locally in one command and edit content in Draft preview."
---

Run Buddha-CMS against this starter directory with zero external database or Git tokens required:

```sh
go run ./cmd/cms -site ./starters/docs
```

Open `http://localhost:8080/` to browse the documentation, or `http://localhost:8080/admin/` to edit guides, add pages, and preview `Draft -> Live` diffs.

## Build static output

```sh
go run ./cmd/prerender -site ./starters/docs -frontend ./frontend/dist -out ./dist -pagefind
```

:::component:accordion
title: "Need more?"
items: "When do I need Git?|Connect GitLab, Forgejo, or GitHub when multiple authors collaborate with Draft -> Live review approvals.||Do I need the Forms API or AI bot?|No. Level 1 is purely static HTML + Pagefind search. Add cmd/api or cmd/bot only when you need them."
:::
