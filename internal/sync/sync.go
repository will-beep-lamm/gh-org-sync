package sync

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/google/go-github/v68/github"
	"github.com/rs/zerolog"
)

// Config holds options for the sync run.
type Config struct {
	Org    string               // GitHub organization name
	Dir    string               // Local directory to clone repos into
	Token  string               // GitHub token for API (and HTTPS auth when UseSSH is false)
	Auth   transport.AuthMethod // Auth for git clone/pull (SSH or HTTPS)
	UseSSH bool                 // If true, use SSH URLs (git@github.com:org/repo.git); else HTTPS
	Log    *zerolog.Logger      // Logger; if nil, no logging is performed
}

// Run clones new non-archived repos, pulls main/master for existing repos,
// and removes local directories for repos that are now archived.
func Run(ctx context.Context, client *github.Client, cfg Config) error {
	log := zerolog.Nop()
	if cfg.Log != nil {
		log = *cfg.Log
	}

	log.Info().Str("org", cfg.Org).Str("dir", cfg.Dir).Msg("sync run starting")

	absDir, err := filepath.Abs(cfg.Dir)
	if err != nil {
		log.Error().Err(err).Str("dir", cfg.Dir).Msg("failed to resolve directory")
		return fmt.Errorf("resolve dir: %w", err)
	}
	cfg.Dir = absDir
	log.Debug().Str("dir", cfg.Dir).Msg("using absolute sync directory")

	if err := os.MkdirAll(cfg.Dir, 0755); err != nil {
		log.Error().Err(err).Str("dir", cfg.Dir).Msg("failed to create directory")
		return fmt.Errorf("create dir: %w", err)
	}
	log.Debug().Str("dir", cfg.Dir).Msg("sync directory ready")

	repos, err := listOrgRepos(ctx, client, cfg.Org, log)
	if err != nil {
		log.Error().Err(err).Str("org", cfg.Org).Msg("failed to list organization repositories")
		return err
	}

	activeCount := 0
	for _, r := range repos {
		if r.Name != nil && !r.GetArchived() {
			activeCount++
		}
	}
	log.Info().
		Int("total_repos", len(repos)).
		Int("active_repos", activeCount).
		Int("archived_repos", len(repos)-activeCount).
		Msg("fetched repository list")

	archivedNames := make(map[string]bool)
	var skippedUnstaged []string
	var cloneFailed []string
	var pullFailed []string

	for _, repo := range repos {
		if repo.Name == nil {
			log.Debug().Msg("skipping repo with nil name")
			continue
		}
		name := *repo.Name
		if repo.GetArchived() {
			archivedNames[name] = true
			log.Debug().Str("repo", name).Msg("skipping archived repository")
			continue
		}

		var cloneURL string
		if cfg.UseSSH {
			cloneURL = fmt.Sprintf("git@github.com:%s/%s.git", cfg.Org, name)
		} else {
			cloneURL = fmt.Sprintf("https://github.com/%s/%s.git", cfg.Org, name)
		}
		path := filepath.Join(cfg.Dir, name)
		defaultBranch := repo.GetDefaultBranch()
		if defaultBranch == "" {
			defaultBranch = "main"
		}

		exists, isGit := repoExists(path)
		if !exists || !isGit {
			log.Info().
				Str("repo", name).
				Str("path", path).
				Str("branch", defaultBranch).
				Msg("cloning repository")
			if err := cloneRepo(ctx, path, cloneURL, repo.GetDefaultBranch(), cfg.Auth); err != nil {
				log.Error().Err(err).Str("repo", name).Str("path", path).Msg("clone failed")
				cloneFailed = append(cloneFailed, name)
				continue
			}
			log.Info().Str("repo", name).Str("path", path).Msg("cloned repository")
		} else {
			hasUnstaged, err := worktreeHasUnstagedChanges(path)
			if err != nil {
				log.Error().Err(err).Str("repo", name).Str("path", path).Msg("checking worktree status")
				return fmt.Errorf("status %s: %w", name, err)
			}
			if hasUnstaged {
				log.Debug().Str("repo", name).Str("path", path).Msg("skipping repo with unstaged changes")
				skippedUnstaged = append(skippedUnstaged, name)
				continue
			}
			log.Debug().Str("repo", name).Str("path", path).Msg("repository exists locally, pulling")
			if err := pullRepo(ctx, path, repo.GetDefaultBranch(), cfg.Auth, name, log); err != nil {
				log.Error().Err(err).Str("repo", name).Str("path", path).Msg("pull failed")
				pullFailed = append(pullFailed, name)
				continue
			}
		}
	}

	if err := removeArchivedRepos(cfg.Dir, archivedNames, log); err != nil {
		log.Error().Err(err).Str("dir", cfg.Dir).Msg("failed to remove archived repositories")
		return err
	}

	if len(skippedUnstaged) > 0 {
		log.Info().
			Int("count", len(skippedUnstaged)).
			Strs("repos", skippedUnstaged).
			Msg("skipped repos with unstaged changes (pull not performed)")
	}

	if len(cloneFailed) > 0 {
		log.Info().
			Int("count", len(cloneFailed)).
			Strs("repos", cloneFailed).
			Msg("repos that failed to clone (see errors above)")
	}

	if len(pullFailed) > 0 {
		log.Info().
			Int("count", len(pullFailed)).
			Strs("repos", pullFailed).
			Msg("repos that failed to pull (see errors above)")
	}

	log.Info().Msg("sync run completed")
	return nil
}

func listOrgRepos(ctx context.Context, client *github.Client, org string, log zerolog.Logger) ([]*github.Repository, error) {
	opts := &github.RepositoryListByOrgOptions{
		ListOptions: github.ListOptions{PerPage: 1000},
	}
	var all []*github.Repository
	page := 1
	for {
		log.Debug().Int("page", page).Str("org", org).Msg("fetching repository page")
		repos, resp, err := client.Repositories.ListByOrg(ctx, org, opts)
		if err != nil {
			return nil, fmt.Errorf("list repos: %w", err)
		}
		all = append(all, repos...)
		log.Debug().Int("page", page).Int("count", len(repos)).Int("total", len(all)).Msg("fetched repository page")
		if resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
		page++
	}
	return all, nil
}

func repoExists(path string) (exists bool, isGit bool) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false, false
	}
	_, err = git.PlainOpen(path)
	return true, err == nil
}

// worktreeHasUnstagedChanges reports whether the repo at path has uncommitted
// (unstaged or staged) changes in the worktree.
func worktreeHasUnstagedChanges(path string) (bool, error) {
	r, err := git.PlainOpen(path)
	if err != nil {
		return false, err
	}
	w, err := r.Worktree()
	if err != nil {
		return false, err
	}
	status, err := w.Status()
	if err != nil {
		return false, err
	}
	return !status.IsClean(), nil
}

// preferMainBranch returns the branch to use, preferring main over master.
func preferMainBranch(repoDefault string) string {
	if repoDefault != "" {
		return repoDefault
	}
	return "main"
}

func cloneRepo(ctx context.Context, path, cloneURL, defaultBranch string, auth transport.AuthMethod) error {
	branch := preferMainBranch(defaultBranch)
	opts := &git.CloneOptions{
		URL:   cloneURL,
		Auth:  auth,
		Depth: 1,
	}
	if branch != "" {
		opts.ReferenceName = plumbing.NewBranchReferenceName(branch)
		opts.SingleBranch = true
	}
	_, err := git.PlainCloneContext(ctx, path, false, opts)
	return err
}

func pullRepo(ctx context.Context, path, defaultBranch string, auth transport.AuthMethod, repoName string, log zerolog.Logger) error {
	r, err := git.PlainOpen(path)
	if err != nil {
		return err
	}
	w, err := r.Worktree()
	if err != nil {
		return err
	}

	branch := preferMainBranch(defaultBranch)
	refName := plumbing.NewBranchReferenceName(branch)
	if _, err := r.Reference(refName, true); err != nil {
		refName = plumbing.NewBranchReferenceName("master")
		if _, err2 := r.Reference(refName, true); err2 != nil {
			return fmt.Errorf("neither main nor master found: %w", err)
		}
		branch = "master"
	}

	if err := w.Checkout(&git.CheckoutOptions{Branch: refName}); err != nil {
		return err
	}

	headBefore, _ := r.Reference(plumbing.HEAD, true)
	hashBefore := headBefore.Hash()

	// Try normal pull (fast-forward only)
	err = w.PullContext(ctx, &git.PullOptions{
		RemoteName: "origin",
		Auth:       auth,
	})
	if err == git.NoErrAlreadyUpToDate {
		log.Info().Str("repo", repoName).Msg("repository is up-to-date")
		return nil
	}
	if err == nil {
		logPullResult(r, repoName, hashBefore, log)
		return nil
	}

	// On non-fast-forward, fetch then hard reset to match remote (worktree already clean—we skip repos with uncommitted changes)
	if !isNonFastForwardError(err) {
		return err
	}
	if err := r.FetchContext(ctx, &git.FetchOptions{
		RemoteName: "origin",
		Auth:       auth,
	}); err != nil && err != git.NoErrAlreadyUpToDate {
		return fmt.Errorf("fetch: %w", err)
	}
	remoteRef := plumbing.ReferenceName("refs/remotes/origin/" + branch)
	commit, err := r.Reference(remoteRef, true)
	if err != nil {
		return fmt.Errorf("find origin/%s: %w", branch, err)
	}
	if err := w.Reset(&git.ResetOptions{Commit: commit.Hash(), Mode: git.HardReset}); err != nil {
		return err
	}
	logPullResult(r, repoName, hashBefore, log)
	return nil
}

func logPullResult(r *git.Repository, repoName string, hashBefore plumbing.Hash, log zerolog.Logger) {
	headAfter, err := r.Reference(plumbing.HEAD, true)
	if err != nil {
		log.Info().Str("repo", repoName).Msg("pulled repository")
		return
	}
	hashAfter := headAfter.Hash()
	if hashBefore == hashAfter {
		log.Info().Str("repo", repoName).Msg("repository is up-to-date")
		return
	}
	n, err := countCommitsBetween(r, hashAfter, hashBefore)
	if err != nil {
		log.Info().Str("repo", repoName).Msg("pulled repository")
		return
	}
	log.Info().
		Str("repo", repoName).
		Int("commits", n).
		Msg("pulled repository")
}

// countCommitsBetween returns the number of commits reachable from 'from' but not from 'to' (exclusive of 'to').
func countCommitsBetween(r *git.Repository, from, to plumbing.Hash) (int, error) {
	iter, err := r.Log(&git.LogOptions{From: from})
	if err != nil {
		return 0, err
	}
	defer iter.Close()
	var n int
	for {
		c, err := iter.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
		if c.Hash == to {
			break
		}
		n++
	}
	return n, nil
}

func isNonFastForwardError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "non-fast-forward") || strings.Contains(s, "non fast-forward")
}

func removeArchivedRepos(dir string, archivedNames map[string]bool, log zerolog.Logger) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			log.Debug().Str("dir", dir).Msg("sync directory does not exist, nothing to remove")
			return nil
		}
		return fmt.Errorf("read dir: %w", err)
	}

	var toRemove []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		name := e.Name()
		if !archivedNames[name] {
			continue
		}
		path := filepath.Join(dir, name)
		if _, err := git.PlainOpen(path); err != nil {
			log.Debug().Str("repo", name).Str("path", path).Msg("skipping non-git directory for archived removal")
			continue
		}
		toRemove = append(toRemove, name)
	}

	if len(toRemove) == 0 {
		log.Debug().Msg("no archived repositories to remove locally")
		return nil
	}
	log.Info().Strs("repos", toRemove).Msg("removing locally cloned archived repositories")

	for _, name := range toRemove {
		path := filepath.Join(dir, name)
		if err := os.RemoveAll(path); err != nil {
			log.Error().Err(err).Str("repo", name).Str("path", path).Msg("failed to remove archived repository directory")
			return fmt.Errorf("remove archived %s: %w", name, err)
		}
		log.Info().Str("repo", name).Str("path", path).Msg("removed archived repository")
	}
	return nil
}
