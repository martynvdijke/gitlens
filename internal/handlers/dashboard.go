package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"gitlens/ent"
	"gitlens/ent/event"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	"gitlens/internal/audit"
	"gitlens/internal/auth"
	"gitlens/internal/github"
	mw "gitlens/internal/middleware"
	"gitlens/internal/provider"
	appsync "gitlens/internal/sync"

	"github.com/gin-gonic/gin"
)

// ImportProgress tracks an ongoing repository import job for a user.
type ImportProgress struct {
	Total   int `json:"total"`
	Current int `json:"current"`
}

var (
	importProgressMu sync.Mutex
	importProgress   = map[int64]*ImportProgress{} // userID -> progress
)

type DORAMetrics struct {
	TotalRepos        int     `json:"totalRepos"`
	TotalReleases     int     `json:"totalReleases"`
	TotalCommits      int     `json:"totalCommits"`
	FeatCount         int     `json:"featCount"`
	FixCount          int     `json:"fixCount"`
	DocsCount         int     `json:"docsCount"`
	ChoreCount        int     `json:"choreCount"`
	OtherCount        int     `json:"otherCount"`
	WorkflowSuccesses int     `json:"workflowSuccesses"`
	WorkflowFailures  int     `json:"workflowFailures"`
	WorkflowPassRate  float64 `json:"workflowPassRate"`
	AvgLeadTimeHours  float64 `json:"avgLeadTimeHours"`
	FeatPct           float64 `json:"featPct"`
	FixPct            float64 `json:"fixPct"`
	DocsPct           float64 `json:"docsPct"`
	ChorePct          float64 `json:"chorePct"`
	ReleasesPerRepo   float64 `json:"releasesPerRepo"`
}

type RepoOverview struct {
	TotalRepos    int    `json:"total_repos"`
	OpenPRs       int    `json:"open_prs"`
	FailingRepos  int    `json:"failing_repos"`
	TotalReleases int    `json:"total_releases"`
	LastSyncTime  string `json:"last_sync_time"`
}

// repoJSON is the safe, mobile-facing representation of a repository. It
// deliberately omits internal/owned fields such as webhook secrets.
type repoJSON struct {
	ID                   int         `json:"id"`
	Owner                string      `json:"owner"`
	Name                 string      `json:"name"`
	FullName             string      `json:"full_name"`
	Description          string      `json:"description"`
	HTMLURL              string      `json:"html_url"`
	Language             string      `json:"language"`
	DefaultBranch        string      `json:"default_branch"`
	Provider             string      `json:"provider"`
	WorkflowStatus       string      `json:"workflow_status"`
	LatestCommitSHA      string      `json:"latest_commit_sha"`
	LatestCommitMessage  string      `json:"latest_commit_message"`
	LatestCommitDate     time.Time   `json:"latest_commit_date"`
	LatestReleaseTag     string      `json:"latest_release_tag"`
	LatestReleaseName    string      `json:"latest_release_name"`
	LatestReleaseDate    *time.Time  `json:"latest_release_date,omitempty"`
	TotalCommitsFetched  int         `json:"total_commits_fetched"`
	FeatCount            int         `json:"feat_count"`
	FixCount             int         `json:"fix_count"`
	DocsCount            int         `json:"docs_count"`
	ChoreCount           int         `json:"chore_count"`
	OtherCommitCount     int         `json:"other_commit_count"`
	ReleaseCount         int         `json:"release_count"`
	AvgLeadTimeHours     float64     `json:"avg_lead_time_hours"`
	WorkflowSuccessCount int         `json:"workflow_success_count"`
	WorkflowFailureCount int         `json:"workflow_failure_count"`
	OpenPRCount          int         `json:"open_pr_count"`
	PullRequests         []prSummary `json:"pull_requests"`
	SyncedAt             time.Time   `json:"synced_at"`
	UpdatedAt            time.Time   `json:"updated_at"`
	BackfillStatus       string      `json:"backfill_status"`
}

func toRepoJSON(r *ent.Repository) repoJSON {
	var prs []prSummary
	if r.PullRequests != "" {
		_ = json.Unmarshal([]byte(r.PullRequests), &prs)
	}
	if prs == nil {
		prs = []prSummary{}
	}
	out := repoJSON{
		ID:                   r.ID,
		Owner:                r.Owner,
		Name:                 r.Name,
		FullName:             r.FullName,
		Description:          r.Description,
		HTMLURL:              r.HTMLURL,
		Language:             r.Language,
		DefaultBranch:        r.DefaultBranch,
		Provider:             r.Provider,
		WorkflowStatus:       r.WorkflowStatus,
		LatestCommitSHA:      r.LatestCommitSha,
		LatestCommitMessage:  r.LatestCommitMessage,
		LatestCommitDate:     r.LatestCommitDate,
		LatestReleaseTag:     r.LatestReleaseTag,
		LatestReleaseName:    r.LatestReleaseName,
		TotalCommitsFetched:  r.TotalCommitsFetched,
		FeatCount:            r.FeatCount,
		FixCount:             r.FixCount,
		DocsCount:            r.DocsCount,
		ChoreCount:           r.ChoreCount,
		OtherCommitCount:     r.OtherCommitCount,
		ReleaseCount:         r.ReleaseCount,
		AvgLeadTimeHours:     r.AvgLeadTimeHours,
		WorkflowSuccessCount: r.WorkflowSuccessCount,
		WorkflowFailureCount: r.WorkflowFailureCount,
		OpenPRCount:          r.OpenPrCount,
		PullRequests:         prs,
		SyncedAt:             r.SyncedAt,
		UpdatedAt:            r.UpdatedAt,
		BackfillStatus:       r.BackfillStatus,
	}
	if !r.LatestReleaseDate.IsZero() {
		d := r.LatestReleaseDate
		out.LatestReleaseDate = &d
	}
	return out
}

func toRepoJSONList(repos []*ent.Repository) []repoJSON {
	out := make([]repoJSON, 0, len(repos))
	for _, r := range repos {
		out = append(out, toRepoJSON(r))
	}
	return out
}

type userJSON struct {
	ID        int    `json:"id"`
	Username  string `json:"username"`
	Name      string `json:"name"`
	AvatarURL string `json:"avatar_url"`
	Role      string `json:"role"`
}

func toUserJSON(u *ent.User) *userJSON {
	if u == nil {
		return nil
	}
	role := "user"
	if u.IsAdmin {
		role = "admin"
	}
	return &userJSON{ID: u.ID, Username: u.Login, Name: u.Name, AvatarURL: u.AvatarURL, Role: role}
}

func toPRQueueJSON(prs []PRQueueItem) []PRQueueItem {
	if prs == nil {
		return []PRQueueItem{}
	}
	return prs
}

type DashboardHandler struct {
	client *ent.Client
	store  *mw.SessionStore
	gh     *github.Client
	syncer *appsync.Syncer
	bgCtx  context.Context
	// demoEnabled/demoLogin drive the public "Try the demo" button on the
	// logged-out landing page.
	demoEnabled bool
	demoLogin   string
	// registerWebhook is optionally wired from main to auto-register a GitHub
	// webhook when repositories are imported through the UI.
	registerWebhook func(ctx context.Context, token, owner, repo, hookURL string) error
}

// SetWebhookRegistrar configures per-repo webhook registration for imported
// repositories.
func (h *DashboardHandler) SetWebhookRegistrar(fn func(ctx context.Context, token, owner, repo, hookURL string) error) {
	h.registerWebhook = fn
}

func NewDashboardHandler(client *ent.Client, store *mw.SessionStore, gh *github.Client, syncer *appsync.Syncer) *DashboardHandler {
	return &DashboardHandler{client: client, store: store, gh: gh, syncer: syncer, bgCtx: context.Background()}
}

// SetDemo configures whether the landing page offers the shared demo login.
func (h *DashboardHandler) SetDemo(enabled bool, login string) {
	h.demoEnabled = enabled
	h.demoLogin = login
}

func computeMetrics(repos []*ent.Repository) *DORAMetrics {
	m := &DORAMetrics{
		TotalRepos: len(repos),
	}
	var leadSamples, leadSum float64
	for _, r := range repos {
		m.TotalReleases += r.ReleaseCount
		m.TotalCommits += r.TotalCommitsFetched
		m.FeatCount += r.FeatCount
		m.FixCount += r.FixCount
		m.DocsCount += r.DocsCount
		m.ChoreCount += r.ChoreCount
		m.OtherCount += r.OtherCommitCount
		m.WorkflowSuccesses += r.WorkflowSuccessCount
		m.WorkflowFailures += r.WorkflowFailureCount
		if r.AvgLeadTimeHours > 0 {
			leadSum += r.AvgLeadTimeHours
			leadSamples++
		}
	}
	totalCommits := m.FeatCount + m.FixCount + m.DocsCount + m.ChoreCount + m.OtherCount
	if totalCommits > 0 {
		m.FeatPct = roundPct(float64(m.FeatCount) / float64(totalCommits) * 100)
		m.FixPct = roundPct(float64(m.FixCount) / float64(totalCommits) * 100)
		m.DocsPct = roundPct(float64(m.DocsCount) / float64(totalCommits) * 100)
		m.ChorePct = roundPct(float64(m.ChoreCount) / float64(totalCommits) * 100)
	}
	totalWorkflows := m.WorkflowSuccesses + m.WorkflowFailures
	if totalWorkflows > 0 {
		m.WorkflowPassRate = roundPct(float64(m.WorkflowSuccesses) / float64(totalWorkflows) * 100)
	}
	if leadSamples > 0 {
		m.AvgLeadTimeHours = math.Round(leadSum/leadSamples*10) / 10
	}
	if m.TotalRepos > 0 {
		m.ReleasesPerRepo = math.Round(float64(m.TotalReleases)/float64(m.TotalRepos)*10) / 10
	}
	return m
}

func computeOverview(repos []*ent.Repository) *RepoOverview {
	o := &RepoOverview{
		TotalRepos:    len(repos),
		TotalReleases: 0,
	}
	var latestSync time.Time
	for _, r := range repos {
		o.OpenPRs += r.OpenPrCount
		o.TotalReleases += r.ReleaseCount
		if r.WorkflowStatus == "failure" {
			o.FailingRepos++
		}
		if r.SyncedAt.After(latestSync) {
			latestSync = r.SyncedAt
		}
	}
	if !latestSync.IsZero() {
		o.LastSyncTime = latestSync.Format("Jan 2 15:04")
	}
	return o
}

func roundPct(v float64) float64 {
	return math.Round(v*10) / 10
}

// repoFilters holds structured filter dimensions parsed from query params.
type repoFilters struct {
	Sort     string `json:"sort"`
	Query    string `json:"query"`
	Provider string `json:"provider"`
	Status   string `json:"status"`
	Language string `json:"language"`
	PRs      string `json:"prs"`
}

// HasActiveFilters reports whether any structured filter dimension is set.
func (f repoFilters) HasActiveFilters() bool {
	return f.Provider != "" || f.Status != "" || f.Language != "" || f.PRs != ""
}

// queryRepos builds the tracked-repo query shared by the /repos partial and
// the repos tab render. Text search, sort, and all recognized structured
// filters are AND-combined; unrecognized or empty values are no-ops.
func (h *DashboardHandler) queryRepos(c *gin.Context, userID int64) ([]*ent.Repository, repoFilters, bool) {
	f := repoFilters{
		Sort:     c.Query("sort"),
		Query:    c.Query("q"),
		Provider: c.Query("provider"),
		Status:   c.Query("status"),
		Language: c.Query("language"),
		PRs:      c.Query("prs"),
	}
	order, needsPostSort := parseSortParam(f.Sort)
	query := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(int(userID)))).
		Order(order)
	if f.Query != "" {
		query = query.Where(
			repository.Or(
				repository.FullNameContainsFold(f.Query),
				repository.NameContainsFold(f.Query),
			),
		)
	}
	switch f.Provider {
	case "github", "forgejo":
		query = query.Where(repository.ProviderEQ(f.Provider))
	}
	switch f.Status {
	case "passing":
		query = query.Where(repository.WorkflowStatusEQ("success"))
	case "failing":
		query = query.Where(repository.WorkflowStatusEQ("failure"))
	case "unknown":
		query = query.Where(repository.WorkflowStatusNotIn("success", "failure"))
	}
	if f.Language != "" {
		query = query.Where(repository.LanguageEqualFold(f.Language))
	}
	if f.PRs == "open" {
		query = query.Where(repository.OpenPrCountGTE(1))
	}
	repos, err := query.All(c.Request.Context())
	if err != nil {
		return nil, f, false
	}
	if needsPostSort {
		sortByBuildStatus(repos)
	}
	return repos, f, true
}

func (h *DashboardHandler) ListRepos(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repos, f, ok := h.queryRepos(c, userID)
	if !ok {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch repositories"})
			return
		}
		c.HTML(http.StatusInternalServerError, "repo_list", gin.H{"Error": "Failed to fetch repositories"})
		return
	}
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"repos":       toRepoJSONList(repos),
			"query":       f.Query,
			"sort":        f.Sort,
			"filters":     f,
			"has_filters": f.HasActiveFilters(),
		})
		return
	}
	c.HTML(http.StatusOK, "repo_list", gin.H{
		"Repos":      repos,
		"Query":      f.Query,
		"Sort":       f.Sort,
		"Filters":    f,
		"HasFilters": f.HasActiveFilters(),
	})
}

func (h *DashboardHandler) SyncRepo(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid repo id"})
			return
		}
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
			return
		}
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	r = h.syncer.SyncOne(ctx, r)
	audit.Record(c, h.client, audit.Event{
		Action: "repository.sync", EntityType: "repository", EntityID: strconv.Itoa(r.ID),
		Summary:  "synced repository " + r.FullName,
		Metadata: map[string]any{"repo_id": r.ID, "full_name": r.FullName, "provider": r.Provider},
	})
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "repository": toRepoJSON(r)})
		return
	}
	c.HTML(http.StatusOK, "repo_card", r)
}

// ImportProgressHandler returns the current import progress for the user.
func (h *DashboardHandler) ImportProgressHandler(c *gin.Context) {
	userID := c.GetInt64("user_id")
	importProgressMu.Lock()
	prog, ok := importProgress[userID]
	importProgressMu.Unlock()

	if !ok || prog.Total == 0 {
		c.JSON(http.StatusOK, ImportProgress{Total: 0, Current: 0})
		return
	}

	// Clean up after completion
	if prog.Current >= prog.Total {
		go func() {
			time.Sleep(30 * time.Second)
			importProgressMu.Lock()
			delete(importProgress, userID)
			importProgressMu.Unlock()
		}()
	}

	c.JSON(http.StatusOK, prog)
}

func (h *DashboardHandler) ImportAllRepos(c *gin.Context) {
	userID := c.GetInt64("user_id")
	u, err := h.client.User.Get(c.Request.Context(), int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	ghRepos, err := h.gh.ListRepositories(u.AccessToken)
	if err != nil {
		c.HTML(http.StatusInternalServerError, "repo_list", gin.H{"Error": "Failed to fetch repositories from GitHub", "Filters": repoFilters{}, "HasFilters": false})
		return
	}

	ctx := c.Request.Context()
	var newIDs []int
	for _, r := range ghRepos {
		exists, err := h.client.Repository.Query().
			Where(
				repository.HasUserWith(user.ID(u.ID)),
				repository.GithubID(r.ID),
			).
			Exist(ctx)
		if err != nil {
			log.Printf("Error checking repo existence %s: %v", r.FullName, err)
			continue
		}
		if exists {
			continue
		}

		repo, err := h.client.Repository.Create().
			SetGithubID(r.ID).
			SetOwner(r.Owner).
			SetName(r.Name).
			SetFullName(r.FullName).
			SetDescription(r.Description).
			SetHTMLURL(r.HTMLURL).
			SetLanguage(r.Language).
			SetDefaultBranch(r.DefaultBranch).
			SetUserID(u.ID).
			Save(ctx)
		if err != nil {
			log.Printf("Error creating repo %s: %v", r.FullName, err)
			continue
		}
		newIDs = append(newIDs, repo.ID)
	}

	// Track import progress
	total := len(newIDs)
	prog := &ImportProgress{Total: total, Current: 0}
	importProgressMu.Lock()
	importProgress[userID] = prog
	importProgressMu.Unlock()

	// Sync new repos in background so the HTTP request returns quickly.
	// WebSocket broadcasts push updated repo cards as each sync completes.
	hookURL := buildHookURL(c)
	githubToken := u.AccessToken
	go func() {
		for _, id := range newIDs {
			r, err := h.client.Repository.Get(h.bgCtx, id)
			if err != nil {
				log.Printf("Error fetching new repo ID %d: %v", id, err)
				importProgressMu.Lock()
				prog.Current++
				importProgressMu.Unlock()
				continue
			}
			if h.registerWebhook != nil && githubToken != "" {
				if err := h.registerWebhook(h.bgCtx, githubToken, r.Owner, r.Name, hookURL); err != nil {
					log.Printf("Webhook auto-registration failed for %s: %v", r.FullName, err)
				}
			}
			h.syncer.SyncOne(h.bgCtx, r)
			importProgressMu.Lock()
			prog.Current++
			importProgressMu.Unlock()
		}
	}()

	audit.Record(c, h.client, audit.Event{
		Action: "repository.import_all", EntityType: "user", EntityID: strconv.FormatInt(userID, 10),
		Summary:  "imported " + strconv.Itoa(len(newIDs)) + " GitHub repositories",
		Metadata: map[string]any{"imported_count": len(newIDs), "repo_ids": newIDs},
	})
	repos, _ := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(u.ID))).
		Order(ent.Desc(repository.FieldUpdatedAt)).
		All(ctx)

	c.HTML(http.StatusOK, "repo_list", gin.H{"Repos": repos, "Query": "", "Sort": "", "Filters": repoFilters{}, "HasFilters": false})
}

func (h *DashboardHandler) ListPullRequests(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	var prs []prSummary
	if r.PullRequests != "" {
		json.Unmarshal([]byte(r.PullRequests), &prs)
	}
	passing := 0
	for _, pr := range prs {
		if pr.BuildStatus == "success" {
			passing++
		}
	}

	c.HTML(http.StatusOK, "pr_list", gin.H{
		"Repo":         r,
		"PRs":          prs,
		"Count":        len(prs),
		"PassingCount": passing,
	})
}

// PRQueueItem represents a pull request in the unified cross-repo queue.
type PRQueueItem struct {
	RepoID       int    `json:"repo_id"`
	RepoFullName string `json:"repo_full_name"`
	Number       int    `json:"number"`
	Title        string `json:"title"`
	Author       string `json:"author"`
	CreatedAt    string `json:"created_at"`
	HTMLURL      string `json:"html_url"`
	HeadRef      string `json:"head_ref"`
	BaseRef      string `json:"base_ref"`
	// MergeableState is the provider's mergeability hint, if reported.
	MergeableState string `json:"mergeable_state"`
	// BuildStatus is the CI build status for the PR's head commit
	// (e.g. "success", "failure", "in_progress"). Empty when unknown.
	BuildStatus string `json:"build_status"`
}

// prSummary is the JSON-unmarshalled form of a pull request stored on a Repository.
type prSummary struct {
	Number         int    `json:"n"`
	Title          string `json:"t"`
	Author         string `json:"a"`
	CreatedAt      string `json:"c"`
	HTMLURL        string `json:"h"`
	HeadRef        string `json:"hr"`
	BaseRef        string `json:"br"`
	MergeableState string `json:"ms,omitempty"`
	BuildStatus    string `json:"bs,omitempty"`
}

// sortByBuildStatus orders repos by workflow severity: failures first, then unknown, then success, then no workflows.
func sortByBuildStatus(repos []*ent.Repository) {
	statusRank := map[string]int{
		"failure": 0,
		"unknown": 1,
		"success": 2,
		"":        3,
	}
	sort.SliceStable(repos, func(i, j int) bool {
		ri := statusRank[repos[i].WorkflowStatus]
		rj := statusRank[repos[j].WorkflowStatus]
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(repos[i].FullName) < strings.ToLower(repos[j].FullName)
	})
}

// parseSortParam maps a sort query parameter to an ent ordering function.
// Returns (order, needsPostSort) where needsPostSort indicates the repos
// should be re-sorted in Go after fetching (used for custom multi-tier sorts).
func parseSortParam(sort string) (repository.OrderOption, bool) {
	switch sort {
	case "build_status":
		return ent.Desc(repository.FieldUpdatedAt), true
	case "latest_commit":
		return ent.Desc(repository.FieldLatestCommitDate), false
	case "latest_release":
		return ent.Desc(repository.FieldLatestReleaseDate), false
	case "pass_rate":
		return ent.Asc(repository.FieldWorkflowFailureCount), false
	case "name_asc":
		return ent.Asc(repository.FieldFullName), false
	case "name_desc":
		return ent.Desc(repository.FieldFullName), false
	case "synced_at":
		return ent.Desc(repository.FieldSyncedAt), false
	default:
		return ent.Desc(repository.FieldUpdatedAt), false
	}
}

// Index renders the full page with repos tab as default.
// Repo list is lazy-loaded via htmx so the page (including footer) renders instantly.
func (h *DashboardHandler) Index(c *gin.Context) {
	var u *ent.User

	if uid, ok := auth.GetUserIDFromSession(c); ok {
		u, _ = h.client.User.Get(c.Request.Context(), int(uid))
	} else {
		sessionID, err := c.Cookie("gitlens_session")
		if err == nil {
			userID, ok := h.store.Get(sessionID)
			if ok {
				u, _ = h.client.User.Get(c.Request.Context(), int(userID))
			}
		}
	}

	oidcEnabled := auth.LoadConfig().Valid()

	if u != nil {
		// Check if user needs setup (no tracked repos yet)
		count, countErr := h.client.Repository.Query().
			Where(repository.HasUserWith(user.ID(u.ID))).
			Count(c.Request.Context())

		if countErr == nil && count == 0 && u.AccessToken != "" && u.AccessToken != "oidc" {
			ghRepos, err := h.gh.ListRepositories(u.AccessToken)
			if err == nil {
				available := make([]*github.Repository, len(ghRepos))
				for i, r := range ghRepos {
					available[i] = &github.Repository{
						ID:            r.ID,
						Owner:         r.Owner,
						Name:          r.Name,
						FullName:      r.FullName,
						Description:   r.Description,
						HTMLURL:       r.HTMLURL,
						Language:      r.Language,
						DefaultBranch: r.DefaultBranch,
					}
				}
				c.HTML(http.StatusOK, "index.html", gin.H{
					"User":        u,
					"Repos":       available,
					"Metrics":     computeMetrics(nil),
					"ActiveTab":   "repos",
					"ShowSetup":   true,
					"OIDCEnabled": oidcEnabled,
				})
				return
			}
		}

		// Normal logged-in view — repos lazy-loaded via htmx on the client
		c.HTML(http.StatusOK, "index.html", gin.H{
			"User":        u,
			"Repos":       []*ent.Repository{},
			"Metrics":     computeMetrics(nil),
			"ActiveTab":   "repos",
			"OIDCEnabled": oidcEnabled,
		})
		return
	}

	c.HTML(http.StatusOK, "index.html", gin.H{
		"User":              nil,
		"Repos":             nil,
		"Metrics":           computeMetrics(nil),
		"ActiveTab":         "repos",
		"ForgejoDefaultURL": os.Getenv("FORGEJO_DEFAULT_URL"),
		"DemoEnabled":       h.demoEnabled,
		"DemoLogin":         h.demoLogin,
		"OIDCEnabled":       oidcEnabled,
	})
}

type timelineGroup struct {
	Date   string
	Events []feedEvent
}

// groupEventsByDate groups feed events by date label (Today, Yesterday, or "Jan 2").
func groupEventsByDate(events []feedEvent) []timelineGroup {
	if len(events) == 0 {
		return nil
	}
	today := time.Now().Truncate(24 * time.Hour)
	yesterday := today.Add(-24 * time.Hour)

	var groups []timelineGroup
	var current *timelineGroup

	for _, e := range events {
		eventDate := e.Timestamp.Truncate(24 * time.Hour)
		label := e.Timestamp.Format("Jan 2")
		switch {
		case eventDate.Equal(today):
			label = "Today"
		case eventDate.Equal(yesterday):
			label = "Yesterday"
		}
		if current == nil || current.Date != label {
			if current != nil {
				groups = append(groups, *current)
			}
			current = &timelineGroup{Date: label}
		}
		current.Events = append(current.Events, e)
	}
	if current != nil {
		groups = append(groups, *current)
	}
	return groups
}

// queryHomepageTimeline fetches recent cross-repo events for the homepage timeline.
// Returns the last 7 days of releases, workflow failures, and PR merges, capped at 20.
// Only events for repos belonging to the requesting user are returned.
func (h *DashboardHandler) queryHomepageTimeline(c *gin.Context) []feedEvent {
	userID := c.GetInt64("user_id")
	sinceTime := time.Now().Add(-7 * 24 * time.Hour)

	// Get user's repos for scoping events and name resolution
	repos, _ := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(int(userID)))).
		All(c.Request.Context())
	if len(repos) == 0 {
		return nil
	}

	repoIDSet := make(map[int]struct{ owner, name, full string })
	repoIDs := make([]int, 0, len(repos))
	for _, r := range repos {
		repoIDSet[r.ID] = struct{ owner, name, full string }{r.Owner, r.Name, r.FullName}
		repoIDs = append(repoIDs, r.ID)
	}

	dbEvents, err := h.client.Event.Query().
		Where(
			event.TimestampGTE(sinceTime),
			event.TypeIn(event.TypeRelease, event.TypeWorkflowFailure, event.TypePrMerge),
			event.RepoIDIn(repoIDs...),
		).
		Order(ent.Desc(event.FieldTimestamp)).
		Limit(20).
		All(c.Request.Context())
	if err != nil || len(dbEvents) == 0 {
		return nil
	}

	events := make([]feedEvent, 0, len(dbEvents))
	for _, e := range dbEvents {
		rName, ok := repoIDSet[e.RepoID]
		if !ok {
			continue
		}
		events = append(events, feedEvent{
			ID:        e.ID,
			Type:      string(e.Type),
			Title:     e.Title,
			URL:       e.URL,
			Metadata:  e.Metadata,
			Timestamp: e.Timestamp,
			RepoOwner: rName.owner,
			RepoName:  rName.name,
			RepoFull:  rName.full,
		})
	}
	return events
}

// ReposTab renders the repos tab content (partial, no layout).
func (h *DashboardHandler) ReposTab(c *gin.Context) {
	userID := c.GetInt64("user_id")
	u, _ := h.client.User.Get(c.Request.Context(), int(userID))

	repos, f, _ := h.queryRepos(c, userID)

	// Fetch timeline events for the homepage
	events := h.queryHomepageTimeline(c)
	timelineGroups := groupEventsByDate(events)

	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"user":     toUserJSON(u),
			"repos":    toRepoJSONList(repos),
			"overview": computeOverview(repos),
		})
		return
	}

	c.HTML(http.StatusOK, "repos_tab", gin.H{
		"User":           u,
		"Repos":          repos,
		"ActiveTab":      "repos",
		"Sort":           f.Sort,
		"Query":          f.Query,
		"Filters":        f,
		"HasFilters":     f.HasActiveFilters(),
		"TimelineGroups": timelineGroups,
		"Overview":       computeOverview(repos),
	})
}

// PRsTab renders the unified cross-repo PR queue.
func (h *DashboardHandler) PRsTab(c *gin.Context) {
	data, err := h.fetchPRTabData(c.Request.Context(), int(c.GetInt64("user_id")), c.Query("repo"))
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to fetch data"})
			return
		}
		c.HTML(http.StatusInternalServerError, "prs_tab", gin.H{"Error": "Failed to fetch data"})
		return
	}
	if mw.WantsJSON(c) {
		prs, _ := data["PRs"].([]PRQueueItem)
		repos, _ := data["Repos"].([]*ent.Repository)
		c.JSON(http.StatusOK, gin.H{
			"user":          toUserJSON(data["User"].(*ent.User)),
			"prs":           toPRQueueJSON(prs),
			"repos":         toRepoJSONList(repos),
			"filter_repo":   data["FilterRepo"],
			"passing_count": data["PassingCount"],
		})
		return
	}
	c.HTML(http.StatusOK, "prs_tab", data)
}

type mergeRequest struct {
	RepoID   int `json:"repo_id" form:"repo_id"`
	PRNumber int `json:"pr_number" form:"pr_number"`
}

// fetchPRTabData loads the data needed to render the PR queue tab.
func (h *DashboardHandler) fetchPRTabData(ctx context.Context, userID int, filterRepo string) (map[string]interface{}, error) {
	u, err := h.client.User.Get(ctx, userID)
	if err != nil {
		return nil, err
	}

	repos, err := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(userID))).
		Order(ent.Desc(repository.FieldUpdatedAt)).
		All(ctx)
	if err != nil {
		return nil, err
	}

	var allPRs []PRQueueItem
	for _, r := range repos {
		if r.PullRequests == "" {
			continue
		}
		var prs []prSummary
		if err := json.Unmarshal([]byte(r.PullRequests), &prs); err != nil {
			continue
		}
		for _, pr := range prs {
			allPRs = append(allPRs, PRQueueItem{
				RepoID:         r.ID,
				RepoFullName:   r.FullName,
				Number:         pr.Number,
				Title:          pr.Title,
				Author:         pr.Author,
				CreatedAt:      pr.CreatedAt,
				HTMLURL:        pr.HTMLURL,
				HeadRef:        pr.HeadRef,
				BaseRef:        pr.BaseRef,
				MergeableState: pr.MergeableState,
				BuildStatus:    pr.BuildStatus,
			})
		}
	}

	sort.Slice(allPRs, func(i, j int) bool {
		return allPRs[i].CreatedAt > allPRs[j].CreatedAt
	})

	if filterRepo != "" {
		var filtered []PRQueueItem
		for _, pr := range allPRs {
			if strings.EqualFold(pr.RepoFullName, filterRepo) {
				filtered = append(filtered, pr)
			}
		}
		allPRs = filtered
	}

	passingCount := 0
	for _, pr := range allPRs {
		if pr.BuildStatus == "success" {
			passingCount++
		}
	}

	return gin.H{
		"User":         u,
		"PRs":          allPRs,
		"Repos":        repos,
		"FilterRepo":   filterRepo,
		"PassingCount": passingCount,
		"ActiveTab":    "prs",
		"MergedSet":    map[string]bool{},
		"ClosedSet":    map[string]bool{},
	}, nil
}

// friendlyMergeError maps provider error text to a short, user-facing
// explanation.
func friendlyMergeError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "403"):
		return "Permission denied — your token may lack merge rights, or a branch protection rule blocked the merge."
	case strings.Contains(msg, "404"):
		return "Pull request or repository not found (it may have been deleted or the token lost access)."
	case strings.Contains(msg, "405"):
		return "The PR is not mergeable right now (conflicts or failing checks)."
	case strings.Contains(msg, "409"):
		return "Merge conflict — the PR head changed; refresh and try again."
	case strings.Contains(msg, "rate limit"):
		return "The provider's API rate limit is exhausted; try again later."
	default:
		return "The pull request action failed. Refresh and try again."
	}
}

// friendlyRerunError maps provider error text to a short, user-facing
// explanation for build re-run failures.
func friendlyRerunError(err error) string {
	msg := err.Error()
	switch {
	case strings.Contains(msg, "403"):
		return "Permission denied — your token may lack workflow write access on this repository."
	case strings.Contains(msg, "404"):
		return "Workflow run or repository not found (it may have been deleted or the token lost access)."
	case strings.Contains(msg, "409"):
		return "One or more workflow runs are not in a re-runnable state; refresh and try again."
	case strings.Contains(msg, "rate limit"):
		return "The provider's API rate limit is exhausted; try again later."
	default:
		return "The build re-run request failed. Refresh and try again."
	}
}

// renderPRQueue re-renders the PR queue tab with a toast after a PR
// action, overlaying optimistic merged/closed marks so the row state
// updates before the background sync reconciles. When fetching fresh
// queue data fails, it falls back to a plain-text toast so the request
// still completes.
func (h *DashboardHandler) renderPRQueue(c *gin.Context, ctx context.Context, userID int, toastType, toastMsg, toastDetails string, mergedSet, closedSet map[string]bool) {
	data, fetchErr := h.fetchPRTabData(ctx, userID, c.Query("repo"))
	if fetchErr != nil {
		c.String(http.StatusOK, toastMsg)
		return
	}
	data["ToastType"] = toastType
	data["ToastMessage"] = toastMsg
	if toastDetails != "" {
		data["ToastDetails"] = toastDetails
	}
	if mergedSet != nil {
		data["MergedSet"] = mergedSet
	}
	if closedSet != nil {
		data["ClosedSet"] = closedSet
	}
	c.HTML(http.StatusOK, "prs_tab_with_toast", data)
}

// MergeSinglePR merges a single PR from the unified queue.
func (h *DashboardHandler) MergeSinglePR(c *gin.Context) {
	userID := c.GetInt64("user_id")

	var req mergeRequest
	if err := c.ShouldBind(&req); err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		c.String(http.StatusBadRequest, "Invalid request")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(req.RepoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
			return
		}
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "user not found"})
			return
		}
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	merged, msg, err := p.MergePullRequest(ctx, token, r.Owner, r.Name, req.PRNumber)
	if err != nil {
		log.Printf("Error merging PR #%d for %s: %v", req.PRNumber, r.FullName, err)
		audit.Record(c, h.client, audit.Event{
			Action: "pr.merge", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
			Outcome: "failure", HTTPStatus: http.StatusBadGateway,
			Summary:  fmt.Sprintf("failed to merge PR #%d in %s", req.PRNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": req.PRNumber, "error": friendlyMergeError(err)},
		})
		if mw.WantsJSON(c) {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": fmt.Sprintf("Failed to merge #%d", req.PRNumber), "details": friendlyMergeError(err)})
			return
		}
		h.renderPRQueue(c, ctx, int(userID), "danger", fmt.Sprintf("Failed to merge #%d", req.PRNumber), friendlyMergeError(err), nil, nil)
		return
	}
	if !merged {
		audit.Record(c, h.client, audit.Event{
			Action: "pr.merge", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
			Outcome: "failure", Summary: fmt.Sprintf("merge not completed for PR #%d in %s", req.PRNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "pr_number": req.PRNumber, "details": msg},
		})
		if mw.WantsJSON(c) {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": fmt.Sprintf("Merge failed for #%d", req.PRNumber), "details": msg})
			return
		}
		h.renderPRQueue(c, ctx, int(userID), "warning", fmt.Sprintf("Merge failed for #%d", req.PRNumber), msg, nil, nil)
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "pr.merge", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
		Summary:  fmt.Sprintf("merged PR #%d in %s", req.PRNumber, r.FullName),
		Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": req.PRNumber},
	})
	// Respond immediately; refresh repo state in the background.
	h.syncer.SyncOneBackground(r)
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"ok":      true,
			"message": fmt.Sprintf("PR #%d merged successfully", req.PRNumber),
			"merged":  []string{fmt.Sprintf("%d:%d", r.ID, req.PRNumber)},
		})
		return
	}
	h.renderPRQueue(c, ctx, int(userID), "success", fmt.Sprintf("PR #%d merged successfully", req.PRNumber), "",
		map[string]bool{fmt.Sprintf("%d:%d", r.ID, req.PRNumber): true}, nil)
}

// BatchMergePRs merges selected PRs from the unified queue.
func (h *DashboardHandler) BatchMergePRs(c *gin.Context) {
	userID := c.GetInt64("user_id")
	ctx := c.Request.Context()

	prIDs := c.PostFormArray("pr_ids")
	if len(prIDs) == 0 {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "no PRs selected"})
			return
		}
		c.String(http.StatusBadRequest, "No PRs selected")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	var merged []string
	var failed []string
	// Optimistic "Merged ✓" marks until the background sync reconciles.
	mergedSet := make(map[string]bool)
	// Dedupe background syncs: one per affected repo, fired after the loop.
	affectedRepos := make(map[int]*ent.Repository)

	for _, id := range prIDs {
		parts := strings.SplitN(id, ":", 2)
		if len(parts) != 2 {
			failed = append(failed, id)
			continue
		}
		repoID, err := strconv.Atoi(parts[0])
		if err != nil {
			failed = append(failed, id)
			continue
		}
		prNumber, err := strconv.Atoi(parts[1])
		if err != nil {
			failed = append(failed, id)
			continue
		}

		r, err := h.client.Repository.Query().
			Where(
				repository.ID(repoID),
				repository.HasUserWith(user.ID(int(userID))),
			).
			Only(ctx)
		if err != nil {
			failed = append(failed, fmt.Sprintf("#%d (repo not found)", prNumber))
			continue
		}

		p, token := h.syncer.ProviderFor(u, r)
		ok, msg, err := p.MergePullRequest(ctx, token, r.Owner, r.Name, prNumber)
		if err != nil || !ok {
			reason := msg
			if err != nil {
				reason = friendlyMergeError(err)
			}
			failed = append(failed, fmt.Sprintf("#%d (%s)", prNumber, reason))
			continue
		}
		merged = append(merged, fmt.Sprintf("#%d", prNumber))
		mergedSet[fmt.Sprintf("%d:%d", r.ID, prNumber)] = true
		affectedRepos[r.ID] = r
	}

	// Refresh affected repos in the background (deduped inside the syncer).
	for _, r := range affectedRepos {
		h.syncer.SyncOneBackground(r)
	}

	total := len(merged) + len(failed)

	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"ok":      len(failed) == 0,
			"message": fmt.Sprintf("Merged %d/%d", len(merged), total),
			"merged":  merged,
			"failed":  failed,
		})
		return
	}

	data, err := h.fetchPRTabData(ctx, int(userID), c.Query("repo"))
	if err != nil {
		c.String(http.StatusOK, "Merged %d/%d", len(merged), total)
		return
	}

	data["MergedSet"] = mergedSet
	if len(failed) == 0 {
		data["ToastType"] = "success"
		data["ToastMessage"] = fmt.Sprintf("All %d PR(s) merged successfully!", total)
	} else {
		data["ToastType"] = "warning"
		data["ToastMessage"] = fmt.Sprintf("Merged %d/%d", len(merged), total)
		data["ToastDetails"] = fmt.Sprintf("Failed: %s", strings.Join(failed, ", "))
	}
	c.HTML(http.StatusOK, "prs_tab_with_toast", data)
}

// CloseSinglePR closes a single PR from the unified queue.
func (h *DashboardHandler) CloseSinglePR(c *gin.Context) {
	userID := c.GetInt64("user_id")

	var req mergeRequest
	if err := c.ShouldBind(&req); err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		c.String(http.StatusBadRequest, "Invalid request")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(req.RepoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
			return
		}
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "user not found"})
			return
		}
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	if err := p.ClosePullRequest(ctx, token, r.Owner, r.Name, req.PRNumber); err != nil {
		log.Printf("Error closing PR #%d for %s: %v", req.PRNumber, r.FullName, err)
		audit.Record(c, h.client, audit.Event{
			Action: "pr.close", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
			Outcome: "failure", HTTPStatus: http.StatusBadGateway,
			Summary:  fmt.Sprintf("failed to close PR #%d in %s", req.PRNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": req.PRNumber, "error": friendlyMergeError(err)},
		})
		if mw.WantsJSON(c) {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": fmt.Sprintf("Failed to close #%d", req.PRNumber), "details": friendlyMergeError(err)})
			return
		}
		h.renderPRQueue(c, ctx, int(userID), "danger", fmt.Sprintf("Failed to close #%d", req.PRNumber), friendlyMergeError(err), nil, nil)
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "pr.close", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
		Summary:  fmt.Sprintf("closed PR #%d in %s", req.PRNumber, r.FullName),
		Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": req.PRNumber},
	})
	// Respond immediately; refresh repo state in the background.
	h.syncer.SyncOneBackground(r)
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"ok":      true,
			"message": fmt.Sprintf("PR #%d closed", req.PRNumber),
			"closed":  []string{fmt.Sprintf("%d:%d", r.ID, req.PRNumber)},
		})
		return
	}
	h.renderPRQueue(c, ctx, int(userID), "success", fmt.Sprintf("PR #%d closed", req.PRNumber), "",
		nil, map[string]bool{fmt.Sprintf("%d:%d", r.ID, req.PRNumber): true})
}

// RerunPRBuilds re-queues the failed jobs of a PR's workflow runs from
// the unified queue.
func (h *DashboardHandler) RerunPRBuilds(c *gin.Context) {
	userID := c.GetInt64("user_id")

	var req mergeRequest
	if err := c.ShouldBind(&req); err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request"})
			return
		}
		c.String(http.StatusBadRequest, "Invalid request")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(req.RepoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusNotFound, gin.H{"error": "repository not found"})
			return
		}
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "user not found"})
			return
		}
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	count, err := p.RerunFailedWorkflowRuns(ctx, token, r.Owner, r.Name, req.PRNumber)
	if err != nil {
		if errors.Is(err, provider.ErrUnsupported) {
			if mw.WantsJSON(c) {
				c.JSON(http.StatusOK, gin.H{"ok": false, "message": fmt.Sprintf("Can't re-run builds for #%d", req.PRNumber), "details": "Re-running builds is not supported for this provider."})
				return
			}
			h.renderPRQueue(c, ctx, int(userID), "warning",
				fmt.Sprintf("Can't re-run builds for #%d", req.PRNumber),
				"Re-running builds is not supported for this provider.", nil, nil)
			return
		}
		log.Printf("Error re-running builds for PR #%d for %s: %v", req.PRNumber, r.FullName, err)
		if mw.WantsJSON(c) {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": fmt.Sprintf("Failed to re-run builds for #%d", req.PRNumber), "details": friendlyRerunError(err)})
			return
		}
		h.renderPRQueue(c, ctx, int(userID), "danger",
			fmt.Sprintf("Failed to re-run builds for #%d", req.PRNumber), friendlyRerunError(err), nil, nil)
		return
	}
	if count == 0 {
		audit.Record(c, h.client, audit.Event{
			Action: "pr.rerun", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
			Outcome: "failure", Summary: fmt.Sprintf("no failed builds to re-run for PR #%d in %s", req.PRNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "pr_number": req.PRNumber, "count": 0},
		})
		if mw.WantsJSON(c) {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": fmt.Sprintf("No failed builds for #%d", req.PRNumber), "details": "No completed runs with a failing conclusion match this PR's head commit."})
			return
		}
		h.renderPRQueue(c, ctx, int(userID), "warning",
			fmt.Sprintf("No failed builds for #%d", req.PRNumber),
			"No completed runs with a failing conclusion match this PR's head commit.", nil, nil)
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "pr.rerun", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, req.PRNumber),
		Summary:  fmt.Sprintf("re-queued %d failed build(s) for PR #%d in %s", count, req.PRNumber, r.FullName),
		Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": req.PRNumber, "count": count},
	})
	// Respond immediately; refresh repo state in the background.
	h.syncer.SyncOneBackground(r)
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": fmt.Sprintf("Re-queued %d failed build(s) for #%d", count, req.PRNumber), "count": count})
		return
	}
	h.renderPRQueue(c, ctx, int(userID), "success",
		fmt.Sprintf("Re-queued %d failed build(s) for #%d", count, req.PRNumber), "", nil, nil)
}

// BatchClosePRs closes selected PRs from the unified queue.
func (h *DashboardHandler) BatchClosePRs(c *gin.Context) {
	userID := c.GetInt64("user_id")
	ctx := c.Request.Context()

	prIDs := c.PostFormArray("pr_ids")
	if len(prIDs) == 0 {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "no PRs selected"})
			return
		}
		c.String(http.StatusBadRequest, "No PRs selected")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	var closed []string
	var failed []string
	// Optimistic "Closed ✓" marks until the background sync reconciles.
	closedSet := make(map[string]bool)
	// Dedupe background syncs: one per affected repo, fired after the loop.
	affectedRepos := make(map[int]*ent.Repository)

	for _, id := range prIDs {
		parts := strings.SplitN(id, ":", 2)
		if len(parts) != 2 {
			failed = append(failed, id)
			continue
		}
		repoID, err := strconv.Atoi(parts[0])
		if err != nil {
			failed = append(failed, id)
			continue
		}
		prNumber, err := strconv.Atoi(parts[1])
		if err != nil {
			failed = append(failed, id)
			continue
		}

		r, err := h.client.Repository.Query().
			Where(
				repository.ID(repoID),
				repository.HasUserWith(user.ID(int(userID))),
			).
			Only(ctx)
		if err != nil {
			failed = append(failed, fmt.Sprintf("#%d (repo not found)", prNumber))
			continue
		}

		p, token := h.syncer.ProviderFor(u, r)
		if err := p.ClosePullRequest(ctx, token, r.Owner, r.Name, prNumber); err != nil {
			failed = append(failed, fmt.Sprintf("#%d (%s)", prNumber, friendlyMergeError(err)))
			continue
		}
		closed = append(closed, fmt.Sprintf("#%d", prNumber))
		closedSet[fmt.Sprintf("%d:%d", r.ID, prNumber)] = true
		affectedRepos[r.ID] = r
	}

	// Refresh affected repos in the background (deduped inside the syncer).
	for _, r := range affectedRepos {
		h.syncer.SyncOneBackground(r)
	}

	total := len(closed) + len(failed)

	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"ok":      len(failed) == 0,
			"message": fmt.Sprintf("Closed %d/%d", len(closed), total),
			"closed":  closed,
			"failed":  failed,
		})
		return
	}

	data, err := h.fetchPRTabData(ctx, int(userID), c.Query("repo"))
	if err != nil {
		c.String(http.StatusOK, "Closed %d/%d", len(closed), total)
		return
	}

	data["ClosedSet"] = closedSet
	if len(failed) == 0 {
		data["ToastType"] = "success"
		data["ToastMessage"] = fmt.Sprintf("All %d PR(s) closed successfully!", total)
	} else {
		data["ToastType"] = "warning"
		data["ToastMessage"] = fmt.Sprintf("Closed %d/%d", len(closed), total)
		data["ToastDetails"] = fmt.Sprintf("Failed: %s", strings.Join(failed, ", "))
	}
	c.HTML(http.StatusOK, "prs_tab_with_toast", data)
}

// BatchMergePassingPRs merges all PRs with a successful build status from the unified queue.
// It respects the optional ?repo= filter so "Merge All Passing" in a filtered view only merges that repo.
// PRs with mergeableState dirty/blocked are skipped to avoid deterministic failures.
func (h *DashboardHandler) BatchMergePassingPRs(c *gin.Context) {
	userID := c.GetInt64("user_id")
	ctx := c.Request.Context()
	filterRepo := c.Query("repo")

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	data, err := h.fetchPRTabData(ctx, int(userID), filterRepo)
	if err != nil {
		c.String(http.StatusInternalServerError, "Failed to fetch PR data")
		return
	}
	prs, _ := data["PRs"].([]PRQueueItem)
	var passing []PRQueueItem
	for _, pr := range prs {
		if pr.BuildStatus != "success" {
			continue
		}
		if pr.MergeableState == "dirty" || pr.MergeableState == "blocked" {
			continue
		}
		passing = append(passing, pr)
	}
	if len(passing) == 0 {
		if mw.WantsJSON(c) {
			c.JSON(http.StatusOK, gin.H{"ok": false, "message": "No passing PRs to merge", "details": "No PRs with Build: Passing (and mergeable) in the current filter."})
			return
		}
		h.renderPRQueue(c, ctx, int(userID), "warning", "No passing PRs to merge", "No PRs with Build: Passing (and mergeable) in the current filter.", nil, nil)
		return
	}

	var merged []string
	var failed []string
	mergedSet := make(map[string]bool)
	affectedRepos := make(map[int]*ent.Repository)

	for _, pr := range passing {
		r, err := h.client.Repository.Query().
			Where(
				repository.ID(pr.RepoID),
				repository.HasUserWith(user.ID(int(userID))),
			).
			Only(ctx)
		if err != nil {
			failed = append(failed, fmt.Sprintf("#%d (%s: repo not found)", pr.Number, pr.RepoFullName))
			continue
		}
		p, token := h.syncer.ProviderFor(u, r)
		ok, msg, err := p.MergePullRequest(ctx, token, r.Owner, r.Name, pr.Number)
		if err != nil || !ok {
			reason := msg
			if err != nil {
				reason = friendlyMergeError(err)
			}
			failed = append(failed, fmt.Sprintf("#%d (%s: %s)", pr.Number, pr.RepoFullName, reason))
			continue
		}
		merged = append(merged, fmt.Sprintf("#%d (%s)", pr.Number, pr.RepoFullName))
		mergedSet[fmt.Sprintf("%d:%d", r.ID, pr.Number)] = true
		affectedRepos[r.ID] = r
	}

	for _, r := range affectedRepos {
		h.syncer.SyncOneBackground(r)
	}

	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"ok":      len(failed) == 0,
			"message": fmt.Sprintf("Merged %d/%d passing", len(merged), len(passing)),
			"merged":  merged,
			"failed":  failed,
		})
		return
	}

	fresh, fetchErr := h.fetchPRTabData(ctx, int(userID), filterRepo)
	if fetchErr != nil {
		c.String(http.StatusOK, "Merged %d/%d passing", len(merged), len(passing))
		return
	}
	fresh["MergedSet"] = mergedSet
	if len(failed) == 0 {
		fresh["ToastType"] = "success"
		fresh["ToastMessage"] = fmt.Sprintf("All %d passing PR(s) merged!", len(merged))
	} else {
		fresh["ToastType"] = "warning"
		fresh["ToastMessage"] = fmt.Sprintf("Merged %d/%d passing", len(merged), len(passing))
		fresh["ToastDetails"] = fmt.Sprintf("Failed: %s", strings.Join(failed, ", "))
	}
	c.HTML(http.StatusOK, "prs_tab_with_toast", fresh)
}

// MergePassingPRs merges all passing PRs for a single repo card, using stored PR build status.
// Skips PRs that are dirty/blocked.
func (h *DashboardHandler) MergePassingPRs(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}
	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}
	var prs []prSummary
	if r.PullRequests != "" {
		json.Unmarshal([]byte(r.PullRequests), &prs)
	}
	var passing []prSummary
	for _, pr := range prs {
		if pr.BuildStatus == "success" && pr.MergeableState != "dirty" && pr.MergeableState != "blocked" {
			passing = append(passing, pr)
		}
	}
	if len(passing) == 0 {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "warning",
			"ToastMessage": "No passing PRs to merge",
			"ToastDetails": "No PRs with Build: Passing (and mergeable) for this repository.",
		})
		return
	}
	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}
	p, token := h.syncer.ProviderFor(u, r)
	var failed []int
	for _, pr := range passing {
		ok, _, err := p.MergePullRequest(ctx, token, r.Owner, r.Name, pr.Number)
		if err != nil || !ok {
			failed = append(failed, pr.Number)
		}
	}
	h.syncer.SyncOneBackground(r)
	if len(failed) > 0 {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "warning",
			"ToastMessage": fmt.Sprintf("Merged %d/%d passing", len(passing)-len(failed), len(passing)),
			"ToastDetails": fmt.Sprintf("Failed: %v", failed),
		})
	} else {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "success",
			"ToastMessage": fmt.Sprintf("All %d passing PR(s) merged!", len(passing)),
		})
	}
}

// MetricsTab renders the DORA metrics page.
func (h *DashboardHandler) MetricsTab(c *gin.Context) {
	userID := c.GetInt64("user_id")
	u, _ := h.client.User.Get(c.Request.Context(), int(userID))

	repos, _ := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(int(userID)))).
		Order(ent.Desc(repository.FieldUpdatedAt)).
		All(c.Request.Context())

	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{
			"user":    toUserJSON(u),
			"repos":   toRepoJSONList(repos),
			"metrics": computeMetrics(repos),
		})
		return
	}

	c.HTML(http.StatusOK, "metrics_tab", gin.H{
		"User":      u,
		"Repos":     repos,
		"Metrics":   computeMetrics(repos),
		"ActiveTab": "metrics",
	})
}

func (h *DashboardHandler) MergePR(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}
	prNumber, err := strconv.Atoi(c.Param("number"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid PR number")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	merged, msg, err := p.MergePullRequest(ctx, token, r.Owner, r.Name, prNumber)
	if err != nil {
		log.Printf("Error merging PR #%d for %s: %v", prNumber, r.FullName, err)
		audit.Record(c, h.client, audit.Event{
			Action: "pr.merge", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, prNumber),
			Outcome: "failure", HTTPStatus: http.StatusBadGateway,
			Summary:  fmt.Sprintf("failed to merge PR #%d in %s", prNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": prNumber, "error": friendlyMergeError(err)},
		})
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "danger",
			"ToastMessage": fmt.Sprintf("Failed to merge #%d", prNumber),
			"ToastDetails": friendlyMergeError(err),
		})
		return
	}
	if !merged {
		audit.Record(c, h.client, audit.Event{
			Action: "pr.merge", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, prNumber),
			Outcome: "failure", Summary: fmt.Sprintf("merge not completed for PR #%d in %s", prNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "pr_number": prNumber, "details": msg},
		})
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "warning",
			"ToastMessage": fmt.Sprintf("Merge failed for #%d", prNumber),
			"ToastDetails": msg,
		})
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "pr.merge", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, prNumber),
		Summary:  fmt.Sprintf("merged PR #%d in %s", prNumber, r.FullName),
		Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": prNumber},
	})
	h.syncer.SyncOneBackground(r)
	c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
		"Repo":         r,
		"ToastType":    "success",
		"ToastMessage": fmt.Sprintf("PR #%d merged successfully", prNumber),
	})
}

func (h *DashboardHandler) MergeAllPRs(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	prs, err := p.ListPullRequests(ctx, token, r.Owner, r.Name)
	if err != nil {
		log.Printf("Error listing PRs for merge-all on %s: %v", r.FullName, err)
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "danger",
			"ToastMessage": "Failed to list pull requests",
			"ToastDetails": friendlyMergeError(err),
		})
		return
	}

	var failed []int
	for _, pr := range prs {
		merged, _, err := p.MergePullRequest(ctx, token, r.Owner, r.Name, pr.Number)
		if err != nil || !merged {
			failed = append(failed, pr.Number)
		}
	}

	h.syncer.SyncOneBackground(r)

	if len(failed) > 0 {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "warning",
			"ToastMessage": fmt.Sprintf("Merged %d PR(s)", len(prs)-len(failed)),
			"ToastDetails": fmt.Sprintf("Failed: %v", failed),
		})
	} else {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "success",
			"ToastMessage": fmt.Sprintf("All %d PR(s) merged successfully!", len(prs)),
		})
	}
}

// ClosePR closes a single PR from a repo card.
func (h *DashboardHandler) ClosePR(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}
	prNumber, err := strconv.Atoi(c.Param("number"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid PR number")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	if err := p.ClosePullRequest(ctx, token, r.Owner, r.Name, prNumber); err != nil {
		log.Printf("Error closing PR #%d for %s: %v", prNumber, r.FullName, err)
		audit.Record(c, h.client, audit.Event{
			Action: "pr.close", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, prNumber),
			Outcome: "failure", HTTPStatus: http.StatusBadGateway,
			Summary:  fmt.Sprintf("failed to close PR #%d in %s", prNumber, r.FullName),
			Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": prNumber, "error": friendlyMergeError(err)},
		})
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "danger",
			"ToastMessage": fmt.Sprintf("Failed to close #%d", prNumber),
			"ToastDetails": friendlyMergeError(err),
		})
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "pr.close", EntityType: "pull_request", EntityID: fmt.Sprintf("%d:%d", r.ID, prNumber),
		Summary:  fmt.Sprintf("closed PR #%d in %s", prNumber, r.FullName),
		Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID, "pr_number": prNumber},
	})
	h.syncer.SyncOneBackground(r)
	c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
		"Repo":         r,
		"ToastType":    "success",
		"ToastMessage": fmt.Sprintf("PR #%d closed", prNumber),
	})
}

// CloseAllPRs closes every open PR for a repo card.
func (h *DashboardHandler) CloseAllPRs(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	p, token := h.syncer.ProviderFor(u, r)
	prs, err := p.ListPullRequests(ctx, token, r.Owner, r.Name)
	if err != nil {
		log.Printf("Error listing PRs for close-all on %s: %v", r.FullName, err)
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "danger",
			"ToastMessage": "Failed to list pull requests",
			"ToastDetails": friendlyMergeError(err),
		})
		return
	}

	var failed []int
	for _, pr := range prs {
		if err := p.ClosePullRequest(ctx, token, r.Owner, r.Name, pr.Number); err != nil {
			failed = append(failed, pr.Number)
		}
	}

	h.syncer.SyncOneBackground(r)

	if len(failed) > 0 {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "warning",
			"ToastMessage": fmt.Sprintf("Closed %d PR(s)", len(prs)-len(failed)),
			"ToastDetails": fmt.Sprintf("Failed: %v", failed),
		})
	} else {
		c.HTML(http.StatusOK, "repo_card_with_toast", gin.H{
			"Repo":         r,
			"ToastType":    "success",
			"ToastMessage": fmt.Sprintf("All %d PR(s) closed successfully!", len(prs)),
		})
	}
}

func (h *DashboardHandler) RenovateRebaseAll(c *gin.Context) {
	userID := c.GetInt64("user_id")
	repoID, err := strconv.Atoi(c.Param("id"))
	if err != nil {
		c.String(http.StatusBadRequest, "Invalid repo ID")
		return
	}

	ctx := c.Request.Context()
	r, err := h.client.Repository.Query().
		Where(
			repository.ID(repoID),
			repository.HasUserWith(user.ID(int(userID))),
		).
		Only(ctx)
	if err != nil {
		c.String(http.StatusNotFound, "Repository not found")
		return
	}

	u, err := h.client.User.Get(ctx, int(userID))
	if err != nil {
		c.String(http.StatusInternalServerError, "User not found")
		return
	}

	err = h.gh.RebaseAllOpenPRs(u.AccessToken, r.Owner, r.Name)
	if err != nil {
		log.Printf("Error triggering Renovate rebase-all on %s: %v", r.FullName, err)
		if mw.WantsJSON(c) {
			c.JSON(http.StatusInternalServerError, gin.H{"error": fmt.Sprintf("failed to trigger Renovate rebase: %v", err)})
			return
		}
		c.String(http.StatusInternalServerError, "Failed to trigger Renovate rebase: %v", err)
		return
	}

	audit.Record(c, h.client, audit.Event{
		Action: "renovate.rebase_all", EntityType: "repository", EntityID: strconv.Itoa(r.ID),
		Summary:  "triggered Renovate rebase-all for " + r.FullName,
		Metadata: map[string]any{"repo": r.FullName, "repo_id": r.ID},
	})
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{"ok": true, "message": fmt.Sprintf("Renovate rebase-all triggered successfully for %s!", r.FullName)})
		return
	}
	c.String(http.StatusOK, "Renovate rebase-all triggered successfully for %s!", r.FullName)
}

// WallTab renders the e-ink wall dashboard (large, text-only repo cards).
func (h *DashboardHandler) WallTab(c *gin.Context) {
	uid := c.GetInt64("user_id")
	if uid == 0 {
		c.Status(http.StatusUnauthorized)
		return
	}

	query := h.client.Repository.Query().Where(repository.HasUserWith(user.IDEQ(int(uid))))
	repos, err := query.Order(ent.Desc(repository.FieldSyncedAt)).All(c.Request.Context())
	if err != nil {
		log.Printf("dashboard: failed to load wall tab: %v", err)
		c.HTML(http.StatusInternalServerError, "wall_tab", gin.H{"Error": "Unable to load repositories."})
		return
	}

	c.HTML(http.StatusOK, "wall_tab", gin.H{"Repos": repos})
}
