---
name: "source-command-verify"
description: "Run the build-validator subagent to check build, vet, tests, and lint on the current tree."
---

# source-command-verify

Use this skill when the user asks to run the migrated source command `verify`.

## Command Template

Launch the `build-validator` subagent. Return its verdict verbatim — do not re-run the checks yourself.
