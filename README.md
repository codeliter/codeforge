# Codeforge

An AI helper for your code. It answers questions, makes changes, and reviews pull requests in your voice.
It runs on [Empryo](https://empryo.com).

## How it works

- **Persona:** `codeforge init` learns how you write code and text from your Git history, so its changes and reviews read like yours. [More](TECHNICAL.md#2-initialisation-personas-and-repair)
- **Model roles:** each job has its own model: one writes the code, an expert takes the hard pieces, cheap judges size reviews, and reviewers from other model families check the work. [More](TECHNICAL.md#4-effort-routing-and-model-roles)
- **Modes:** `chat`, `work`, `ticket`, `review` and `respond` each run one agent with its own instructions. Tasks start at medium effort and the agent raises it when the work needs it.
- **Guard:** every command and tool call is checked before it runs; reviews stay read-only, and the agent cannot change Codeforge's own settings. On macOS the agent's shell commands run in a sandbox that cannot read `.env` files or SSH keys, so a dependency or test cannot leak them. [More](TECHNICAL.md#3-enforcement-boundaries)
- **Gate and review:** a change is sized, reviewed, and for larger ones checked by second reviewers. Their blockers are checked against the code before anything is posted, and you edit the review and pick the decision. [More](TECHNICAL.md#5-reviews-and-independent-checks)
- **Memory:** sessions, reviews and learned habits are kept, so the next review of a PR follows up on the last one. [More](TECHNICAL.md#6-state-and-recovery)

## Install

```sh
brew install codeliter/tap/codeforge
```

You also need Git 2.54 or newer and GitHub CLI (`gh`).

Homebrew installs tab completion for zsh, bash and fish. Built from source? Add one line to your shell's startup file:
`source <(codeforge completion zsh)` in `~/.zshrc`, `source <(codeforge completion bash)` in `~/.bashrc`, or
`codeforge completion fish | source` in `~/.config/fish/config.fish`.

From source, use `make install`: it installs both `codeforge` and `codeforge-forms`, its menus and review view.

```sh
git clone https://github.com/codeliter/codeforge && cd codeforge && make install
```

## Set up a project

```sh
cd your-project
codeforge init
```

A checklist opens with every step and where it stands: Empryo, model providers (sign in to a subscription or paste an API key, hidden), the provider order and backups, the models for each job, Git, the GitHub CLI, the IDE changes open in, and your persona. Enter on **Set up everything left** runs the steps still to do one after another; any step can be changed later from `codeforge setup`, which shows the same checklist; its persona step goes on to `codeforge init`. With `--yes` or no terminal the steps run in order instead.

Codeforge then learns how
you work in this project and keeps it under `~/.codeforge/repos/`, outside the repository, so there is nothing to check in. Run `codeforge persona share` to put it in the repository as `.codeforge/persona.md` for your team; a shared persona wins over your own.

No history yet? `codeforge init --persona` lets you start from **oss**, **pragmatic**, **regulated** or **startup**.
For rules that apply to every project, use `codeforge init --global` (`~/.codeforge/persona/`, one file a section).

## Use it

```sh
codeforge work "Fix the login bug and test it"
codeforge chat "Where is the login code?"
codeforge ticket --ticket APP-123 "Fix the login bug"
codeforge review 123
codeforge respond 123
```

Or run `codeforge` and pick a mode. **Not sure? Start with `work`.**

| Mode | Use it when you want… |
| --- | --- |
| `work` | a change built and tested, without ticket or PR steps. |
| `chat` | an explanation, a plan, or a small edit. |
| `ticket` | a ticket taken to a verified change and a draft PR. Other models review it first and blocking findings go back to the agent (up to 3 rounds). |
| `review` | a read-only review of a PR, or of your local changes with no number. |
| `respond` | to address the feedback on your PR. |

The job runs in your terminal; when it finishes, a chat screen opens for follow-up questions.

Picked the wrong one? In chat, work and ticket, when your message clearly fits another mode, the agent asks once whether
to switch. Pick yes and the tab switches and carries on with your request in the same reply, with nothing to repeat.

To be walked through a change the agent made, run `codeforge explain`. It explains a session, not your current branch:
the work and ticket sessions started in this directory are listed, newest first, and the agent of the one you pick
tours its change (where to read, its decisions, what it did not verify, questions to check you could defend it).
Each stop shows its code with added lines marked `+` and removed ones `-`; the first stop in a file also shows every
other place the change touches there. When stops use each other, a Map step draws them as the review's Map does: a graph
of which changed code calls which.
Sessions started in another directory or worktree, and chat or review sessions, are not offered. With one session, or
no terminal to ask on, it takes the latest; `--pick` always asks, and `codeforge explain SESSION` names one by ID or prefix.

To pick up earlier work, run `codeforge sessions`: it lists this directory's sessions, newest first, with when, mode,
title, turns, time spent, cost and model, under a search box; type to narrow the list, Enter opens the session in its
own mode. A pane beside the list shows the start of your first and last messages in the session you are on (under the list on a narrow terminal). `--all` lists every project's sessions (those started at its root) and opens the one you pick in its project; `--list` prints them
instead. Empryo's own session list does not know codeforge's modes, so use this one.

## Reviews

`codeforge review` shows the review by file: each finding with its code, then a final comment and a suggested
decision. Enter or a click opens a file, `c` chats about it, `q` quits.

| To | Use |
| --- | --- |
| Post it as a GitHub review | `p`, then `1` Approve, `2` Comment or `3` Request changes |
| Post comments you can delete later | `p`, then `4` |
| Post the suggested decision without asking | `--comment=yes` |
| Post without the view | answer the question on the terminal |
| Review a PR without being offered to post | `--no-comment` |
| Follow up on your earlier review | `codeforge review 98`, or `--follow-up` to stop if there is none |
| Review your branch and run its tests | `codeforge gate` |

Files with blocking findings come first and tests last. In the view:

| To | Press |
| --- | --- |
| Search the review | `/`, then `n` and `N` for the next match and the one before; `esc` clears it |
| Go to the next finding, file or blocking finding | `]` `[`, `}` `{`, `B` |
| Open the finding's code in `$EDITOR` at its line | `o` (its place is also a link your terminal can open) |
| See more code, or everything the change did to the file | `+`, `d` |
| See where the code is used, and the docs of what it names | `R` |
| Have the reviewer explain a finding now | `E` |
| Rewrite, delete or ask about a finding; ask about the whole review | `e`, `x`, `?`, `A`; `s` sends them |
| Mark a finding as read, or a whole file on its row | `r` |
| Show or hide the outline (terminals of 150 columns or more) | `t` |
| List every key | `H` |

When the places with findings use each other, a Map row above the files draws them as a graph: each function a dot
in its file's colour, each call an arrow, laid out so code that calls each other sits together. Click a function to go
to its finding. Where Empryo has indexed the repository, the calls come from its Genome; otherwise from names in the
code.

On a PR you reviewed before, codeforge follows up: a verdict on each of your open threads, replies and resolves
the settled ones (never a blocker on a promise), then reviews only the new commits. `--fresh` starts over.
When the author explains why a non-blocking point is not a problem and the reason holds, the reviewer agrees in your
voice, resolves the thread, drops the point and suggests the decision that now fits, Approve when nothing blocks.

```sh
codeforge review 98               # follow up on your earlier review of PR 98, after the author replied or pushed fixes
codeforge review 98 --follow-up   # the same, but stop if you never reviewed it
codeforge review 98 --fresh       # a full review again instead
```

A follow-up offers the decisions under `p` without `--comment`; nothing is posted until you pick one.

Reviews are read-only and the model never posts; you do.

## Answering reviews

`codeforge respond` works through the open review threads on your branch's PR: it judges each comment on evidence,
commits the fixes that hold, and drafts a reply in your voice. It then shows the threads in the same view, by file:
the code the reviewer commented on, their comment, the verdict, the fix's diff and the draft reply. `p` pushes the
fixes and posts the replies, `c` continues in a chat to change any of them, and `q` leaves with nothing pushed or posted.

## It learns

- **How to check your work:** the test, lint and build commands that pass here are suggested to the agent next time.
  See them with `codeforge learn habits`.
- **Your corrections:** a correction you type in two sessions ("always use table-driven tests") becomes a rule for
  that directory. `codeforge learn rules` lists them, `codeforge learn forget R1` removes one.

Review sessions learn nothing, and only your own prompts count.

## Models and providers

Codeforge works out of the box. To pick models per job or set a provider order with backups:

```sh
codeforge models configure   # choose
codeforge models plan        # check, changes nothing
codeforge models apply       # write to Empryo, after you confirm
codeforge provider configure # primary provider and backups
```

Details in [docs/models.md](docs/models.md).

## Theme

Codeforge's screens use its own theme, **Codeforge Steel** (dark or light, to match your terminal), and put your own
Empryo theme back when they close. Set `CODEFORGE_THEME=off` to keep yours.

## Resume, update, help

```sh
codeforge --resume SESSION_ID          # from the same project; the mode is kept
brew update && brew upgrade codeforge  # Codeforge updates its own setup on the next run
codeforge help
```

How it works, with diagrams and research citations: [TECHNICAL.md](TECHNICAL.md).
