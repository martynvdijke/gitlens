package handlers

import (
	"fmt"
	"html/template"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"gitlens/internal/provider"

	"github.com/gin-gonic/gin"
)

func newWrappedTestEngine(h *YearOverviewHandler, userID int64) *gin.Engine {
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	engine.SetHTMLTemplate(template.Must(template.New("wrapped.html").Parse(
		`TITLE={{.Title}} ACTIVE={{.ActiveTab}} YEAR={{.DefaultYear}} USER={{.User.Login}} YEARS={{range .Years}}{{.}},{{end}}`)))
	authed := engine.Group("/", func(c *gin.Context) { c.Set("user_id", userID); c.Next() })
	authed.GET("/wrapped", h.Wrapped)
	return engine
}

// parseWrappedYears extracts the comma-separated YEARS=... list from the stub body.
func parseWrappedYears(t *testing.T, body string) []int {
	t.Helper()
	idx := strings.Index(body, "YEARS=")
	if idx < 0 {
		t.Fatalf("no YEARS= in body: %s", body)
	}
	raw := strings.TrimSpace(body[idx+len("YEARS="):])
	raw = strings.TrimSuffix(raw, ",")
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	years := make([]int, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		n, err := strconv.Atoi(p)
		if err != nil {
			t.Fatalf("invalid year %q in body: %s", p, body)
		}
		years = append(years, n)
	}
	return years
}

func containsInt(list []int, v int) bool {
	for _, n := range list {
		if n == v {
			return true
		}
	}
	return false
}

func TestWrapped(t *testing.T) {
	currentYear := time.Now().UTC().Year()
	oldestDefaultYear := currentYear - 9
	if oldestDefaultYear < 2020 {
		oldestDefaultYear = 2020
	}

	tests := []struct {
		name       string
		path       string
		wantYear   int
		wantYearIn []int
		wantFirst  int
	}{
		{
			name:       "default year is current UTC year",
			path:       "/wrapped",
			wantYear:   currentYear,
			wantYearIn: []int{currentYear, oldestDefaultYear},
		},
		{
			name:       "explicit year 2024",
			path:       "/wrapped?year=2024",
			wantYear:   2024,
			wantYearIn: []int{2024, currentYear},
		},
		{
			name:       "invalid year falls back to current",
			path:       "/wrapped?year=abc",
			wantYear:   currentYear,
			wantYearIn: []int{currentYear, 2020},
		},
		{
			name:       "out of range year 1999 falls back to current",
			path:       "/wrapped?year=1999",
			wantYear:   currentYear,
			wantYearIn: []int{currentYear, 2020},
		},
		{
			name:       "lower bound 2020 accepted",
			path:       "/wrapped?year=2020",
			wantYear:   2020,
			wantYearIn: []int{2020, currentYear},
		},
		{
			name:       "requested year outside default window is included and sorted",
			path:       fmt.Sprintf("/wrapped?year=%d", currentYear+1),
			wantYear:   currentYear + 1,
			wantYearIn: []int{currentYear + 1, currentYear, oldestDefaultYear},
			wantFirst:  currentYear + 1,
		},
		{
			name:       "upper bound 2100 accepted",
			path:       "/wrapped?year=2100",
			wantYear:   2100,
			wantYearIn: []int{2100, currentYear},
		},
		{
			name:       "year above upper bound falls back to current",
			path:       "/wrapped?year=2101",
			wantYear:   currentYear,
			wantYearIn: []int{currentYear},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, client := newYearOverviewTestHandler(t, map[string]provider.Provider{})
			u := createMergeUser(t, client)
			engine := newWrappedTestEngine(h, int64(u.ID))

			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			engine.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("expected status 200, got %d (body: %s)", w.Code, w.Body.String())
			}
			body := w.Body.String()

			if !strings.Contains(body, fmt.Sprintf("YEAR=%d", tc.wantYear)) {
				t.Errorf("expected DefaultYear %d in body, got: %s", tc.wantYear, body)
			}
			if !strings.Contains(body, "TITLE=Wrapped") {
				t.Errorf("expected Title Wrapped in body, got: %s", body)
			}
			if !strings.Contains(body, "ACTIVE=year") {
				t.Errorf("expected ActiveTab year in body, got: %s", body)
			}
			if !strings.Contains(body, "USER="+u.Login) {
				t.Errorf("expected user %q in body, got: %s", u.Login, body)
			}

			years := parseWrappedYears(t, body)
			for _, y := range tc.wantYearIn {
				if !containsInt(years, y) {
					t.Errorf("expected year %d in Years %v", y, years)
				}
			}
			if tc.wantFirst != 0 && (len(years) == 0 || years[0] != tc.wantFirst) {
				t.Errorf("expected first year %d, got Years %v", tc.wantFirst, years)
			}
			for i := 1; i < len(years); i++ {
				if years[i-1] <= years[i] {
					t.Errorf("Years not sorted descending: %v", years)
					break
				}
			}
		})
	}
}
