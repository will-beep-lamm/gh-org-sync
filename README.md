# gh-org-sync

Sync a GitHub organization’s repositories to a local directory: clone new non-archived repos, pull existing ones (main/master), and remove local clones of repos that are now archived on GitHub.

## Prerequisites

- **Go** 1.25 or later (for building)
- **GitHub API token** with `repo` scope (for listing org repos)
- **SSH agent** with a key that has access to the org’s repos (for clone/pull over SSH)

## Setup

1. **Token**  
   Create a [GitHub personal access token](https://github.com/settings/tokens) with `repo` scope and set it in your environment:
   ```bash
   export GITHUB_ACCESS_TOKEN="ghp_..."
   ```

2. **SSH**  
   Ensure your SSH key is in the agent and that GitHub (and, if applicable, SSO for the org) is set up:
   ```bash
   ssh-add -l                    # should list your key
   ssh -T git@github.com         # should authenticate successfully
   ```
   If you use GitHub org SSO, authorize your key for that org in GitHub → Settings → SSH and GPG keys → Configure SSO.

## Build

```bash
go build -o gh-org-sync ./cmd/gh-org-sync
```

## Usage

```bash
./gh-org-sync -org <organization> [-dir <directory>] [-debug]
```

| Flag     | Required | Default | Description                                      |
|----------|----------|---------|--------------------------------------------------|
| `-org`   | yes      | —       | GitHub organization name to sync                 |
| `-dir`   | no       | `.`     | Local directory to clone repos into             |
| `-debug` | no       | `false` | Enable debug logging                             |

**Example**

```bash
export GITHUB_ACCESS_TOKEN="$(gh auth token)"
./gh-org-sync -org my-org -dir ~/src/my-org
```

## Behavior

- **New repos:** Non-archived repos that don’t exist locally (or aren’t a git repo) are cloned into `<dir>/<repo-name>`.
- **Existing repos:** Repos that already exist and are git repos get a pull on main (or master). Repos with **unstaged or staged changes** are skipped (no pull).
- **Archived repos:** Local directories whose name matches a repo that is **archived** on GitHub **and** is a git repo are removed. Other folders (e.g. non-git project dirs or names not in the org) are left alone.
- **GitHub host key:** The tool accepts GitHub’s official SSH host keys even when `~/.ssh/known_hosts` is empty; you don’t need to run `ssh-keyscan` for github.com.

## Troubleshooting

| Error / symptom | What to do |
|----------------|------------|
| `GITHUB_ACCESS_TOKEN environment variable is required` | Set `GITHUB_ACCESS_TOKEN` (e.g. `export GITHUB_ACCESS_TOKEN="$(gh auth token)"`). |
| `SSH agent required` or `unable to authenticate... no supported methods remain` | Start ssh-agent, add your key (`ssh-add` or `ssh-add -A`), and run the sync from a terminal where `ssh -T git@github.com` works. If you run from an IDE, run the binary in a normal terminal so it sees your `SSH_AUTH_SOCK`. |
| `knownhosts: key mismatch` or `key is unknown` | Add GitHub’s key: `ssh-keyscan github.com >> ~/.ssh/known_hosts`. The tool also has a built-in fallback for github.com, so this is only needed for other hosts. |
| Repos with local changes not pulling | By design, repos with uncommitted (staged or unstaged) changes are skipped. Commit or stash, then run sync again. |

## License

See [LICENSE](LICENSE) if present.
