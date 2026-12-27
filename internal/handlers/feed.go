package handlers

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"gitlens/ent"
	"gitlens/ent/event"
	"gitlens/ent/repository"
	"gitlens/ent/user"
	mw "gitlens/internal/middleware"

	"github.com/gin-gonic/gin"
)

type FeedHandler struct {
	client *ent.Client
}

func NewFeedHandler(client *ent.Client) *FeedHandler {
	return &FeedHandler{client: client}
}

type feedEvent struct {
	ID        int       `json:"id"`
	Type      string    `json:"type"`
	Title     string    `json:"title"`
	URL       string    `json:"url"`
	Metadata  string    `json:"metadata"`
	Timestamp time.Time `json:"timestamp"`
	RepoOwner string    `json:"repo_owner"`
	RepoName  string    `json:"repo_name"`
	RepoFull  string    `json:"repo_full"`
}

type feedGroup struct {
	Date   string      `json:"date"` // "Today", "Yesterday", "May 24"
	Events []feedEvent `json:"events"`
}

type feedData struct {
	Groups []feedGroup `json:"groups"`
	Since  string      `json:"since"`
	Types  string      `json:"types"`
	Count  int         `json:"count"`
	Repo   string      `json:"repo"`
	Repos  []string    `json:"repos"`
}

func (h *FeedHandler) Feed(c *gin.Context) {
	data := h.queryFeed(c)
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, data)
		return
	}
	c.HTML(http.StatusOK, "feed", data)
}

func (h *FeedHandler) FeedFilter(c *gin.Context) {
	data := h.queryFeed(c)
	if mw.WantsJSON(c) {
		c.JSON(http.StatusOK, data)
		return
	}
	c.HTML(http.StatusOK, "feed", data)
}

func (h *FeedHandler) queryFeed(c *gin.Context) *feedData {
	userID := c.GetInt64("user_id")
	u, err := h.client.User.Get(c.Request.Context(), int(userID))
	if err != nil {
		return &feedData{Groups: nil, Since: "7d", Types: "all", Repo: "", Repos: []string{}}
	}

	since := c.DefaultQuery("since", "7d")
	typesParam := c.DefaultQuery("types", "all")
	repoFilter := c.Query("repo")

	if c.Request.Method == "POST" {
		since = c.DefaultPostForm("since", "7d")
		typesParam = c.DefaultPostForm("types", "all")
		repoFilter = c.DefaultPostForm("repo", "")
	}

	var sinceTime time.Time
	switch since {
	case "24h":
		sinceTime = time.Now().Add(-24 * time.Hour)
	case "7d":
		sinceTime = time.Now().Add(-7 * 24 * time.Hour)
	case "30d":
		sinceTime = time.Now().Add(-30 * 24 * time.Hour)
	default:
		sinceTime = time.Time{} // zero = no filter
	}

	userRepos, err := h.client.Repository.Query().
		Where(repository.HasUserWith(user.ID(u.ID))).
		All(c.Request.Context())
	if err != nil {
		userRepos = nil
	}

	repos := make([]string, 0, len(userRepos))
	for _, r := range userRepos {
		repos = append(repos, r.FullName)
	}
	sort.SliceStable(repos, func(i, j int) bool {
		return strings.ToLower(repos[i]) < strings.ToLower(repos[j])
	})

	if len(userRepos) == 0 {
		return &feedData{Groups: nil, Since: since, Types: typesParam, Count: 0, Repo: "", Repos: repos}
	}

	repoIDs := make([]int, 0, len(userRepos))
	repoNames := make(map[int]struct{ owner, name, full string }, len(userRepos))
	selectedRepo := ""
	for _, r := range userRepos {
		if repoFilter != "" && r.FullName != repoFilter {
			continue
		}
		repoIDs = append(repoIDs, r.ID)
		repoNames[r.ID] = struct{ owner, name, full string }{r.Owner, r.Name, r.FullName}
		if repoFilter != "" {
			selectedRepo = r.FullName
		}
	}

	if len(repoIDs) == 0 {
		return &feedData{Groups: nil, Since: since, Types: typesParam, Count: 0, Repo: "", Repos: repos}
	}

	typeEnums := make([]event.Type, 0)
	if typesParam != "" && typesParam != "all" {
		for _, t := range strings.Split(typesParam, ",") {
			switch strings.TrimSpace(t) {
			case "release":
				typeEnums = append(typeEnums, event.TypeRelease)
			case "workflow_failure":
				typeEnums = append(typeEnums, event.TypeWorkflowFailure)
			case "pr_merge":
				typeEnums = append(typeEnums, event.TypePrMerge)
			}
		}
	}
	applyTypeFilter := len(typeEnums) > 0
	failureRequested := true
	nonFailureEnums := make([]event.Type, 0, len(typeEnums))
	foundFailure := false
	for _, t := range typeEnums {
		if t == event.TypeWorkflowFailure {
			foundFailure = true
			continue
		}
		nonFailureEnums = append(nonFailureEnums, t)
	}
	if applyTypeFilter {
		failureRequested = foundFailure
	}
	baseQuery := func() *ent.EventQuery {
		q := h.client.Event.Query().
			Where(event.RepoIDIn(repoIDs...))
		if !sinceTime.IsZero() {
			q = q.Where(event.TimestampGTE(sinceTime))
		}
		return q
	}

	dbEvents := make([]*ent.Event, 0)

	if failureRequested {
		failQuery := baseQuery().
			Where(event.TypeEQ(event.TypeWorkflowFailure)).
			Order(ent.Desc(event.FieldTimestamp)).
			Limit(100)
		failures, err := failQuery.All(c.Request.Context())
		if err == nil {
			dbEvents = append(dbEvents, failures...)
		}
	}

	remaining := 100 - len(dbEvents)
	if remaining > 0 {
		skipNonFailure := applyTypeFilter && len(nonFailureEnums) == 0
		if !skipNonFailure {
			nonFailQuery := baseQuery().
				Order(ent.Desc(event.FieldTimestamp)).
				Limit(remaining)
			if applyTypeFilter {
				nonFailQuery = nonFailQuery.Where(event.TypeIn(nonFailureEnums...))
			} else {
				nonFailQuery = nonFailQuery.Where(event.TypeNEQ(event.TypeWorkflowFailure))
			}
			nonFailures, err := nonFailQuery.All(c.Request.Context())
			if err == nil {
				dbEvents = append(dbEvents, nonFailures...)
			}
		}
	}

	if len(dbEvents) == 0 {
		return &feedData{Groups: nil, Since: since, Types: typesParam, Count: 0, Repo: selectedRepo, Repos: repos}
	}

	// Group events by date
	groups := make([]feedGroup, 0)
	var currentGroup *feedGroup
	today := time.Now().Truncate(24 * time.Hour)
	yesterday := today.Add(-24 * time.Hour)

	for _, e := range dbEvents {
		rName := repoNames[e.RepoID]
		dayStart := e.Timestamp.Truncate(24 * time.Hour)
		dateLabel := ""
		switch {
		case dayStart.Equal(today):
			dateLabel = "Today"
		case dayStart.Equal(yesterday):
			dateLabel = "Yesterday"
		default:
			dateLabel = dayStart.Format("Jan 2, 2006")
		}

		if currentGroup == nil || currentGroup.Date != dateLabel {
			if currentGroup != nil {
				groups = append(groups, *currentGroup)
			}
			currentGroup = &feedGroup{Date: dateLabel}
		}

		currentGroup.Events = append(currentGroup.Events, feedEvent{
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
	if currentGroup != nil {
		groups = append(groups, *currentGroup)
	}

	return &feedData{
		Groups: groups,
		Since:  since,
		Types:  typesParam,
		Count:  len(dbEvents),
		Repo:   selectedRepo,
		Repos:  repos,
	}
}
