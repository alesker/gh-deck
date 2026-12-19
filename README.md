# gh-deck

A GitHub CLI extension for browsing open pull requests in your terminal.
**PRs on deck** shows PRs you're involved in across repositories. In a GitHub
checkout, Deck opens **Current repo** first. Press `Tab` to switch views.

## Install

To install a [published release](https://github.com/alesker/gh-deck/releases)
with an authenticated [GitHub CLI](https://cli.github.com/):

```sh
gh extension install alesker/gh-deck
```

Update with `gh extension upgrade deck`. For a source checkout, [build locally](#build-locally).

## Usage

Run `gh deck`. Use the arrow keys or `hjkl` to move, `o` to open a PR in
your browser, `r` to refresh, and `q` to quit. Press `a` and paste a PR URL
to add yourself as a reviewer.

## Configuration

Optionally create `deck.yml` in the GitHub CLI config directory (usually
`~/.config/gh/deck.yml`) or run `gh deck --config PATH`.

```yaml
refreshInterval: 15s  # Positive duration; default: 1m
keybindings:
  prs:
    - key: ctrl+d
      name: Diff  # Optional; defaults to the key
      command: gh pr diff "{{.URL}}" --web
```

Each shortcut requires a unique, unreserved `key` and a shell `command`.
Commands use Go templates with the selected PR's `{{.URL}}`, `{{.RepoName}}`,
`{{.PrNumber}}`, and `{{.Host}}`. Deck sets `GH_HOST` to the PR's host.

## Build locally

Requires Go 1.27.

```sh
go build -o gh-deck .
gh extension install .
```
