package github

import (
	"context"

	"github.com/google/go-github/v68/github"
	"golang.org/x/oauth2"
)

// NewClient returns a GitHub API client authenticated with the given token.
func NewClient(ctx context.Context, token string) (*github.Client, error) {
	ts := oauth2.StaticTokenSource(&oauth2.Token{AccessToken: token})
	tc := oauth2.NewClient(ctx, ts)
	return github.NewClient(tc), nil
}
