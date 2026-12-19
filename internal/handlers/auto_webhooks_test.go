package handlers

import (
	"context"
	"testing"

	"github.com/gin-gonic/gin"
	_ "github.com/mattn/go-sqlite3"
)

func TestPublicBaseURL(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("prefers APP_URL", func(t *testing.T) {
		t.Setenv("APP_URL", "https://app.example.com/some/path/")
		t.Setenv("GITHUB_REDIRECT_URL", "https://github.example.com/auth/github/callback")
		t.Setenv("OIDC_REDIRECT_URL", "https://oidc.example.com/api/auth/oidc/callback")
		if got := PublicBaseURL(); got != "https://app.example.com" {
			t.Fatalf("PublicBaseURL() = %q, want https://app.example.com", got)
		}
	})

	t.Run("falls back to GITHUB_REDIRECT_URL", func(t *testing.T) {
		t.Setenv("APP_URL", "")
		t.Setenv("GITHUB_REDIRECT_URL", "https://gitlens.vandijke.xyz/auth/github/callback")
		t.Setenv("OIDC_REDIRECT_URL", "https://oidc.example.com/api/auth/oidc/callback")
		if got := PublicBaseURL(); got != "https://gitlens.vandijke.xyz" {
			t.Fatalf("PublicBaseURL() = %q, want https://gitlens.vandijke.xyz", got)
		}
	})

	t.Run("falls back to OIDC_REDIRECT_URL", func(t *testing.T) {
		t.Setenv("APP_URL", "")
		t.Setenv("GITHUB_REDIRECT_URL", "")
		t.Setenv("OIDC_REDIRECT_URL", "https://auth.example.com/api/auth/oidc/callback")
		if got := PublicBaseURL(); got != "https://auth.example.com" {
			t.Fatalf("PublicBaseURL() = %q, want https://auth.example.com", got)
		}
	})

	t.Run("empty when nothing configured", func(t *testing.T) {
		t.Setenv("APP_URL", "")
		t.Setenv("GITHUB_REDIRECT_URL", "")
		t.Setenv("OIDC_REDIRECT_URL", "")
		if got := PublicBaseURL(); got != "" {
			t.Fatalf("PublicBaseURL() = %q, want empty", got)
		}
	})
}

func TestGitHubApp_AutoRegisterWebhooks(t *testing.T) {
	stub := newWebhookStub(t)
	handler, client := newTestGitHubAppHandler(t)
	handler.SetDeployEnabled(true)
	ctx := context.Background()

	u, err := client.User.Create().
		SetGithubID(6000).SetLogin("autoreg").SetAccessToken("gh-token").
		Save(ctx)
	if err != nil {
		t.Fatalf("create user: %v", err)
	}
	for _, r := range []struct {
		id          int64
		owner, name string
	}{
		{600, "autoreg", "repo-one"},
		{601, "autoreg", "repo-two"},
	} {
		if _, err := client.Repository.Create().
			SetGithubID(r.id).SetOwner(r.owner).SetName(r.name).
			SetFullName(r.owner + "/" + r.name).
			SetHTMLURL("https://github.com/" + r.owner + "/" + r.name).
			SetDefaultBranch("main").SetUserID(u.ID).
			Save(ctx); err != nil {
			t.Fatalf("create repo: %v", err)
		}
	}
	// Forgejo repositories must not be sent to the GitHub API.
	if _, err := client.Repository.Create().
		SetProvider("forgejo").
		SetGithubID(602).SetOwner("autoreg").SetName("forgejo-repo").
		SetFullName("autoreg/forgejo-repo").
		SetHTMLURL("https://codeberg.org/autoreg/forgejo-repo").
		SetDefaultBranch("main").SetUserID(u.ID).
		Save(ctx); err != nil {
		t.Fatalf("create forgejo repo: %v", err)
	}
	// Users without a usable GitHub token are skipped.
	demo, _ := client.User.Create().
		SetGithubID(6001).SetLogin("demo").SetAccessToken("demo").Save(ctx)
	if _, err := client.Repository.Create().
		SetGithubID(603).SetOwner("demo").SetName("demo-repo").
		SetFullName("demo/demo-repo").
		SetHTMLURL("https://github.com/demo/demo-repo").
		SetDefaultBranch("main").SetUserID(demo.ID).
		Save(ctx); err != nil {
		t.Fatalf("create demo repo: %v", err)
	}

	checked, failed := handler.AutoRegisterWebhooks(ctx, "https://gitlens.vandijke.xyz/")
	if checked != 2 || failed != 0 {
		t.Fatalf("AutoRegisterWebhooks = (%d checked, %d failed), want (2, 0)", checked, failed)
	}
	if len(stub.posts) != 2 {
		t.Fatalf("expected 2 webhook registrations, got %d", len(stub.posts))
	}
	wantEvents := []string{"push", "workflow_run", "release", "registry_package"}
	for _, p := range stub.posts {
		if p.Config.URL != "https://gitlens.vandijke.xyz/webhook/github" {
			t.Errorf("unexpected webhook URL: %s", p.Config.URL)
		}
		if !equalStringSlices(p.Events, wantEvents) {
			t.Errorf("expected events %v, got %v", wantEvents, p.Events)
		}
	}
}

func TestGitHubApp_AutoRegisterWebhooks_RepairsStaleHook(t *testing.T) {
	stub := newWebhookStub(t)
	handler, client := newTestGitHubAppHandler(t)
	handler.SetDeployEnabled(true)
	ctx := context.Background()

	u, _ := client.User.Create().
		SetGithubID(6100).SetLogin("staleuser").SetAccessToken("gh-token").Save(ctx)
	if _, err := client.Repository.Create().
		SetGithubID(610).SetOwner("staleuser").SetName("stale-repo").
		SetFullName("staleuser/stale-repo").
		SetHTMLURL("https://github.com/staleuser/stale-repo").
		SetDefaultBranch("main").SetUserID(u.ID).
		Save(ctx); err != nil {
		t.Fatalf("create repo: %v", err)
	}

	// Hook exists from an older GitLens version: missing registry_package.
	stub.existing = "https://gitlens.vandijke.xyz/webhook/github"
	stub.existingID = 321
	stub.existingEvents = []string{"push", "release"}

	checked, failed := handler.AutoRegisterWebhooks(ctx, "https://gitlens.vandijke.xyz")
	if checked != 1 || failed != 0 {
		t.Fatalf("AutoRegisterWebhooks = (%d, %d), want (1, 0)", checked, failed)
	}
	if len(stub.posts) != 0 {
		t.Fatalf("expected no new webhooks, got %d POSTs", len(stub.posts))
	}
	if len(stub.patches) != 1 || stub.patches[0].ID != 321 {
		t.Fatalf("expected 1 PATCH on hook 321, got %+v", stub.patches)
	}
}

func TestGitHubApp_RegisterRepoWebhook_SkipsNonGitHubTokens(t *testing.T) {
	stub := newWebhookStub(t)
	handler, _ := newTestGitHubAppHandler(t)
	handler.SetDeployEnabled(true)

	for _, token := range []string{"", "oidc", "demo"} {
		if err := handler.RegisterRepoWebhook(context.Background(), token, "owner", "repo", "https://example.com/webhook/github"); err != nil {
			t.Fatalf("RegisterRepoWebhook(%q) error: %v", token, err)
		}
	}
	if len(stub.posts) != 0 {
		t.Fatalf("expected no registrations for unusable tokens, got %d", len(stub.posts))
	}
}
