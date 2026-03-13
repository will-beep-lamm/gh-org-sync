package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"

	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/will-beep-lamm/gh-org-sync/internal/github"
	"github.com/will-beep-lamm/gh-org-sync/internal/sync"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"golang.org/x/crypto/ssh"
)

// GitHub's official SSH host keys (from https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/githubs-ssh-key-fingerprints).
// Used as fallback when ~/.ssh/known_hosts is empty or doesn't list github.com.
const githubKnownHosts = `github.com ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIOMqqnkVzrm0SdG6UOoqKLsabgH5C9okWi0dh2l9GKJl
github.com ecdsa-sha2-nistp256 AAAAE2VjZHNhLXNoYTItbmlzdHAyNTYAAAAIbmlzdHAyNTYAAABBBEmKSENjQEezOmxkZMy7opKgwFB9nkt5YRrYMjNuG5N87uRgg6CLrbo5wAdT/y6v0mKV0U2w0WZ2YB/++Tpockg=
github.com ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABgQCj7ndNxQowgcQnjshcLrqPEiiphnt+VTTvDP6mHBL9j1aNUkY4Ue1gvwnGLVlOhGeYrnZaMgRK6+PKCUXaDbC7qtbW8gIkhL7aGCsOr/C56SJMy/BCZfxd1nWzAOxSDPgVsmerOBYfNqltV9/hWCqBywINIR+5dIg6JTJ72pcEpEjcYgXkE2YEFXV1JHnsKgbLWNlhScqb2UmyRkQyytRLtL+38TGxkxCflmO+5Z8CSSNY7GidjMIZ7Q4zMjA2n1nGrlTDkzwDCsw+wqFPGQA179cnfGWOWRVruj16z6XyvxvjJwbz0wQZ75XK5tKSb7FNyeIEs4TT4jk+S4dhPeAUC5y+bDYirYgM4GC7uEnztnZyaVWQ7B381AK4Qdrwt51ZqExKbQpTUNn+EjqoTwvqNj4kqx5QUCI0ThS/YkOxJCXmPUWZbhjpCg56i+2aB6CmK2JGhn57K5mj0MNdBXA4/WnwH6XoPWJzK5Nyu2zB3nAZp+S5hpQs+p1vN1/wsjk=
`

func main() {
	debug := flag.Bool("debug", false, "enable debug logging")
	org := flag.String("org", "", "GitHub organization name (required)")
	dir := flag.String("dir", ".", "Local directory to clone repos into")
	flag.Parse()

	// Configure zerolog: human-friendly console output, optional debug level
	zl := zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: "15:04:05"}).
		With().
		Timestamp().
		Logger()
	if *debug {
		zl = zl.Level(zerolog.DebugLevel)
	} else {
		zl = zl.Level(zerolog.InfoLevel)
	}
	log.Logger = zl

	if *org == "" {
		zl.Error().Msg("org is required")
		flag.Usage()
		os.Exit(1)
	}

	token := os.Getenv("GITHUB_ACCESS_TOKEN")
	if token == "" {
		zl.Error().Msg("GITHUB_ACCESS_TOKEN environment variable is required")
		os.Exit(1)
	}

	sshAuth, err := gitssh.NewSSHAgentAuth("git")
	if err != nil {
		zl.Error().Err(err).Msg("SSH agent required: ensure ssh-agent is running and has your key (e.g. ssh-add)")
		os.Exit(1)
	}
	// Use explicit known_hosts path and fallback to GitHub's official keys so sync works
	// when known_hosts is empty or missing github.com ("key is unknown").
	sshAuth.HostKeyCallback = newHostKeyCallback()

	zl.Info().
		Str("org", *org).
		Str("dir", *dir).
		Bool("debug", *debug).
		Msg("starting gh-org-sync")

	ctx := context.Background()
	client, err := github.NewClient(ctx, token)
	if err != nil {
		zl.Error().Err(err).Msg("failed to create GitHub client")
		os.Exit(1)
	}
	zl.Debug().Msg("GitHub API client initialized")

	cfg := sync.Config{Org: *org, Dir: *dir, Token: token, Auth: sshAuth, UseSSH: true, Log: &zl}
	if err := sync.Run(ctx, client, cfg); err != nil {
		zl.Error().Err(err).Msg("sync failed")
		if isSSHAuthError(err) {
			zl.Info().Msg("SSH auth hint: run 'ssh -T git@github.com' to verify. Ensure your key is in the agent (ssh-add -l), added to your GitHub account, and for orgs with SSO that the key is authorized for this organization.")
			zl.Info().Msg("If running from an IDE, run the sync from a terminal where 'ssh -T git@github.com' works; the IDE process may not have SSH_AUTH_SOCK set.")
		}
		if isKnownHostsError(err) {
			zl.Info().Msg("Known hosts hint: add GitHub's key with: ssh-keyscan github.com >> ~/.ssh/known_hosts")
		}
		os.Exit(1)
	}
	zl.Info().Msg("sync completed successfully")
}

func isSSHAuthError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "unable to authenticate") ||
		strings.Contains(s, "no supported methods remain") ||
		(strings.Contains(s, "permission denied") && strings.Contains(s, "publickey"))
}

func isKnownHostsError(err error) bool {
	if err == nil {
		return false
	}
	s := err.Error()
	return strings.Contains(s, "knownhosts") ||
		strings.Contains(s, "key mismatch") ||
		strings.Contains(s, "key is unknown")
}

// newHostKeyCallback returns a callback that uses ~/.ssh/known_hosts when present,
// and always accepts GitHub's official host keys for github.com so sync works when
// known_hosts is empty or missing github.com.
func newHostKeyCallback() ssh.HostKeyCallback {
	var githubKeys []ssh.PublicKey
	for _, line := range strings.Split(strings.TrimSpace(githubKnownHosts), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// known_hosts format: "hostname key-type base64"; ParseAuthorizedKey wants "key-type base64"
		parts := strings.Fields(line)
		if len(parts) >= 3 {
			keyLine := strings.Join(parts[1:], " ")
			if k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(keyLine)); err == nil {
				githubKeys = append(githubKeys, k)
			}
		}
	}

	var userCallback ssh.HostKeyCallback
	if home, err := os.UserHomeDir(); err == nil {
		knownHostsPath := filepath.Join(home, ".ssh", "known_hosts")
		if _, err := os.Stat(knownHostsPath); err == nil {
			if cb, err := gitssh.NewKnownHostsCallback(knownHostsPath); err == nil {
				userCallback = cb
			}
		}
	}

	return func(hostname string, remote net.Addr, key ssh.PublicKey) error {
		if hostname == "github.com" {
			for _, gk := range githubKeys {
				if key.Type() == gk.Type() && bytes.Equal(key.Marshal(), gk.Marshal()) {
					return nil
				}
			}
			return fmt.Errorf("github.com: host key not in allowlist")
		}
		if userCallback != nil {
			return userCallback(hostname, remote, key)
		}
		return fmt.Errorf("knownhosts: key is unknown")
	}
}
