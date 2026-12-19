---
lang: en
url: /guides/schemas-and-content
title: "Schemas & Content"
category: Authoring
order: "02"
summary: "Add documentation sections, FAQ items, or API references using declarative YAML schemas."
---

Every content section is described by a YAML file inside `schemas/`. This starter ships with three schemas:

- **`page.yaml`** — standalone pages (Home, Search, Overview pages).
- **`guide.yaml`** — ordered documentation guides grouped by `category`.
- **`changelog.yaml`** — release entries sorted newest-first by `release_date`.

To add a new section (for example, `tutorial.yaml`), copy `schemas/guide.yaml`, update `name`, `folder`, and `overview.routes`, and restart or save inside CMS Studio.
