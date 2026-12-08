---
name: "source-command-review-branch"
description: "Run the code-reviewer subagent on the current branch diff before opening a PR."
---

# source-command-review-branch

Use this skill when the user asks to run the migrated source command `review-branch`.

## Command Template

Launch the `code-reviewer` subagent. Then launch the `build-validator` subagent. Present both results side-by-side. Do not modify files.
