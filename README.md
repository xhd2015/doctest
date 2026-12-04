> I once thought every domain of test needs a dedicated DSL, now they just become markdowns with code annotation

# doctest

Doc-style test tool: write test cases as markdown decision trees with embedded
Go code, then build and run them.

# Installation
```sh
curl -fsSL https://raw.githubusercontent.com/xhd2015/doctest/master/install.sh | bash

# or go install
go install github.com/xhd2015/doctest/cmd/doctest@latest
```

**Agent skill** (primary TDD flow):

```sh
doctest skill tdd --install --global
# add the skill to ~/.agents/skills/doctest-tdd/SKILL.md
```

# Quick start

**Agents** (after skill install, in `claude code`, `codex`, `grok`, `opencode` etc.):

```md
/doctest-tdd <your feature here>
```

The agent will propose plan first, after you confirmed, it will spawn a `[designer] sub-agent` for test case design, and confirm they're all RED; then spawn another `[implementer] sub-agent` for implementation.

**Run doctests:**

```sh
doctest test ./...
# discovery skips labeled leaves; full suite:
doctest test --label-all ./...
# label expr: doctest test --help
```

# Level data

A tree already says what each level declares, in its `SETUP.md` chain. `data`
runs that chain per level and prints the result; `ui` serves the same thing
with a diff editor.

```sh
doctest data ./test/doctests/GeneratePayments        # table: level, cost, +add ~chg -del
doctest data ./test/doctests/... --json             # every tree under a path, grouped by root
doctest data ./test/doctests/... --web --open       # same, in the explorer (blocks; ctrl-c)
doctest ui   ./test/doctests/GeneratePayments       # alias for `data <dir> --web`
```

`./...` uses the same discovery as `test`/`vet`/`list`. A tree inside another
tree is skipped with a `warning:` on stderr (the outer tree already covers it).
`--json` reports `{"roots":[{"root":…,"nodes":[…]}]}`; a tree that fails to
capture is kept with `error` so the page shows the hole instead of dropping it.

The explorer has three tabs per level: **Setup** (the chain that ran), **Testing
Context** (Monaco diff editor against the level above — side by side, or inline
on a narrow window; the toggle is in the toolbar), and **Spec** (every spec the
level's `ASSERT.md` frontmatter `verifies:`).

Monaco is loaded from the jsDelivr CDN. Offline, point `--monaco-base` (or
`DOCTEST_MONACO_BASE`) at a local mirror; without it the page falls back to
plain JSON and says so in the header.

Capture runs **Setup only**: `Run` and `Assert` exist but are never called, so
no service, DB or network is involved. Each level is executed through the
ordinary runner, so the project's `test.config.json` (pre_test, mock_rules,
xgo instrumentation) applies exactly as it does for `doctest test`.

Data comes from `session.Doctest.Data` (`d.GetOrInitData(fn)` / `d.SetData`):
the root SETUP creates the TestingContext, each deeper level extends it, and
`Run` only reads it. A level that declares nothing still appears, with an empty
snapshot.

# Author notes

- Suite leaves run in one process under **`t.Parallel()`** — no process
  `Setenv`/`Chdir` for isolation (`doctest skill lint --show`,
  `doctest skill code-spec --show`).
- Prefer **in-process** library / `cli.RunWithWriter` leaves; reserve binary e2e
  for full integration (`doctest skill design-principle --show`).
- Inject context via `d *session.Doctest` fields; process cwd is undetermined
  (`doctest skill migrate --show`).

Tree layout, DSN (domain sketch), MECE, Setup/Assert:
`doctest skill doc-spec --show` and design content via designer / tdd-lite embeds.

# Commands

| Area | Commands |
|------|----------|
| Core | `vet`, `build`, `test`, `edit` |
| Level data | `data <dir> --json`, `ui <dir>` |
| Skills | `skill --list` / `--show` / `--install`, `skills update` |
| Agents | `agent generate`, `fill-code`, `design`, `implement`, `with` |
| Metrics | `metrics path\|last\|top\|phases\|summary\|…` |

```sh
doctest --help
doctest test --help
doctest skill --help
```

# Skills

```sh
doctest skill --list
doctest skill tdd --show              # multi-agent TDD orchestrator
doctest skill tdd-lite --show         # single-agent TDD
doctest skill design-principle --show # L1 / L2 / L3
doctest skill review --show           # design review of trees
```

TDD ephemeral requirement paths, modes, and workflow:
`doctest skill tdd --show` (not duplicated here).

# Development

```sh
go test ./libdoc/...
go run ./cmd/doctest test -v ./tests
go build -o doctest ./cmd/doctest
```

Git hooks (optional):

```sh
go run github.com/xhd2015/git-hooks@latest pre-commit add "script-pre-commit" go run ./script/git-hooks/pre-commit
```

Release:

`go run ./script/github/release --dry-run` 

then without `--dry-run` (local `.upload-credentials.json`).
