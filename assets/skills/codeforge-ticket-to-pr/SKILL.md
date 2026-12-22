---
name: codeforge-ticket-to-pr
description: Take a ticket ID to a verified branch and PR text. Use when the task names a ticket or asks for a PR.
---

# Ticket to PR

1. Get the ticket ID. Branch name starts with it: `ABC-123-short-summary`, or the convention in `codeforge-persona`. Ask for the ID only if it is nowhere in the task or branch.
2. Read the ticket and the code it touches. Write a light plan if 3+ files.
3. Implement with `codeforge-code`. Leave the changes uncommitted: the user looks through them before anything is committed.
4. Verify: build, lint, tests for every touched package.
5. Run `codeforge gate` once the work is ready, not after each edit; it reviews uncommitted changes. Judge each Blocking finding against the code, as `codeforge-review-handoff` says: fix the real ones, all in one batch, ask the user about a wrong one, then rerun. The gate runs at most three times on a branch and then refuses: if a Blocking finding remains after the third run, ask the user what now, as the ticket profile's review gate step says. Only the user can accept a finding (`codeforge gate accept`) or allow more runs (`codeforge gate reset`). Ignore Should findings. Pushing and opening the PR never wait for the gate.
6. Ask the user to look through the changes before committing, as the ticket profile's "Before committing" says. Commit only after they say so, in small steps with `codeforge-voice` messages.
7. Draft the PR title and body with `codeforge-voice`. Show it.
8. Ask before opening it, as the ticket profile's step 7 says: "Open the draft PR / Edit it / Not yet". Opening waits for that pick.
