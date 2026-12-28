package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"github.com/gin-gonic/gin"
	"golang.org/x/oauth2"

	"gitlens/ent"
	"gitlens/ent/user"
	"gitlens/internal/audit"
	"gitlens/internal/demo"
)

type oidcProvider struct {
	provider *oidc.Provider
	verifier *oidc.IDTokenVerifier
	oauth    *oauth2.Config
	issuer   string
	clientID string
}

var (
	oidcMu    sync.Mutex
	oidcCache *oidcProvider
)

func getProvider(ctx context.Context, cfg Config) (*oidcProvider, error) {
	oidcMu.Lock()
	defer oidcMu.Unlock()
	if oidcCache != nil && oidcCache.issuer == cfg.IssuerURL && oidcCache.clientID == cfg.ClientID {
		return oidcCache, nil
	}
	p, err := oidc.NewProvider(ctx, cfg.IssuerURL)
	if err != nil {
		return nil, err
	}
	oidcCache = &oidcProvider{
		provider: p,
		verifier: p.Verifier(&oidc.Config{ClientID: cfg.ClientID}),
		oauth: &oauth2.Config{
			ClientID:     cfg.ClientID,
			ClientSecret: cfg.ClientSecret,
			Endpoint:     p.Endpoint(),
			RedirectURL:  cfg.RedirectURL,
			Scopes:       cfg.Scopes,
		},
		issuer:   cfg.IssuerURL,
		clientID: cfg.ClientID,
	}
	return oidcCache, nil
}

// ResetProvider clears cache (for tests).
func ResetProvider() {
	oidcMu.Lock()
	defer oidcMu.Unlock()
	oidcCache = nil
}

func randHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func oidcSecure(c *gin.Context) bool {
	return c.Request != nil && (c.Request.TLS != nil || c.GetHeader("X-Forwarded-Proto") == "https")
}

const (
	oidcMobileCookieName   = "oidc_mobile"
	oidcMobileCookieMaxAge = 600
)

func setOIDCCookieWithMaxAge(c *gin.Context, name, value string, maxAge int) {
	secure := oidcSecure(c)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie(name, value, maxAge, "/", "", secure, true)
}

func setOIDCCookie(c *gin.Context, name, value string) {
	setOIDCCookieWithMaxAge(c, name, value, 300)
}

func clearOIDCCookies(c *gin.Context) {
	secure := oidcSecure(c)
	for _, n := range []string{"oidc_state", "oidc_nonce", "oidc_verifier", oidcMobileCookieName} {
		c.SetSameSite(http.SameSiteLaxMode)
		c.SetCookie(n, "", -1, "/", "", secure, true)
	}
}

// isMobileOIDC reports whether this login flow was started by the mobile app.
// The HttpOnly flag cookie is set by LoginHandler (?mobile=1) and consumed by
// the callback to redirect the handoff code back to the app.
func isMobileOIDC(c *gin.Context) bool {
	v, err := c.Cookie(oidcMobileCookieName)
	return err == nil && v == "1"
}

func redirectMobileAuthError(c *gin.Context, code string) {
	c.Header("Cache-Control", "no-store")
	c.Redirect(http.StatusFound, mobileAuthCallbackURL+"?error="+url.QueryEscape(code))
	c.Abort()
}

func failOIDCCallback(c *gin.Context, entClient *ent.Client, status int, jsonErr, mobileErr string) {
	mobile := isMobileOIDC(c)
	audit.Record(c, entClient, audit.Event{
		ActorType: "anonymous", AuthMethod: "oidc", Action: "auth.login.failure",
		EntityType: "user", Outcome: audit.OutcomeForStatus(status), HTTPStatus: status,
		Summary:  "OIDC login failed: " + mobileErr,
		Metadata: map[string]any{"provider": "oidc", "reason": mobileErr, "mobile": mobile},
	})
	clearOIDCCookies(c)
	if mobile {
		redirectMobileAuthError(c, mobileErr)
		return
	}
	c.JSON(status, gin.H{"error": jsonErr})
}

func clearLegacySessionCookie(c *gin.Context) {
	secure := oidcSecure(c)
	c.SetSameSite(http.SameSiteLaxMode)
	c.SetCookie("gitlens_session", "", -1, "/", "", secure, true)
}

type oidcClaims struct {
	Sub           string `json:"sub"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	Name          string `json:"name"`
	PreferredName string `json:"preferred_username"`
	Nonce         string `json:"nonce"`
}

func StatusHandler(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"enabled": LoadConfig().Valid()})
}

func LoginHandler(entClient *ent.Client) gin.HandlerFunc {
	return func(c *gin.Context) {
		cfg := LoadConfig()
		if !cfg.Valid() {
			c.JSON(http.StatusNotFound, gin.H{"error": "oidc disabled"})
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		defer cancel()
		p, err := getProvider(ctx, cfg)
		if err != nil {
			c.JSON(http.StatusBadGateway, gin.H{"error": "oidc discovery failed"})
			return
		}
		state, err := randHex(16)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate state"})
			return
		}
		nonce, err := randHex(16)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to generate nonce"})
			return
		}
		verifier := oauth2.GenerateVerifier()
		setOIDCCookie(c, "oidc_state", state)
		setOIDCCookie(c, "oidc_nonce", nonce)
		setOIDCCookie(c, "oidc_verifier", verifier)
		if c.Query("mobile") == "1" {
			setOIDCCookieWithMaxAge(c, oidcMobileCookieName, "1", oidcMobileCookieMaxAge)
		} else {
			setOIDCCookieWithMaxAge(c, oidcMobileCookieName, "", -1)
		}
		authURL := p.oauth.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("nonce", nonce))
		c.Header("Cache-Control", "no-store")
		c.Redirect(http.StatusFound, authURL)
	}
}

func CallbackHandler(entClient *ent.Client, mobileStores ...*MobileAuthStore) gin.HandlerFunc {
	var mobileStore *MobileAuthStore
	if len(mobileStores) > 0 {
		mobileStore = mobileStores[0]
	}
	return func(c *gin.Context) {
		cfg := LoadConfig()
		if !cfg.Valid() {
			failOIDCCallback(c, entClient, http.StatusNotFound, "oidc disabled", "oidc_disabled")
			return
		}
		stateCookie, err1 := c.Cookie("oidc_state")
		nonceCookie, err2 := c.Cookie("oidc_nonce")
		verifier, err3 := c.Cookie("oidc_verifier")
		if err1 != nil || err2 != nil || err3 != nil || stateCookie == "" || nonceCookie == "" || verifier == "" {
			failOIDCCallback(c, entClient, http.StatusBadRequest, "invalid state", "invalid_state")
			return
		}
		qState := c.Query("state")
		if qState == "" || subtle.ConstantTimeCompare([]byte(qState), []byte(stateCookie)) != 1 {
			failOIDCCallback(c, entClient, http.StatusBadRequest, "invalid state", "invalid_state")
			return
		}
		ctx, cancel := context.WithTimeout(c.Request.Context(), 15*time.Second)
		defer cancel()
		p, err := getProvider(ctx, cfg)
		if err != nil {
			failOIDCCallback(c, entClient, http.StatusBadGateway, "oidc discovery failed", "oidc_discovery_failed")
			return
		}
		code := c.Query("code")
		if code == "" {
			failOIDCCallback(c, entClient, http.StatusBadRequest, "missing code", "missing_code")
			return
		}
		token, err := p.oauth.Exchange(ctx, code, oauth2.VerifierOption(verifier))
		if err != nil {
			failOIDCCallback(c, entClient, http.StatusUnauthorized, "code exchange failed", "code_exchange_failed")
			return
		}
		raw, ok := token.Extra("id_token").(string)
		if !ok || raw == "" {
			failOIDCCallback(c, entClient, http.StatusUnauthorized, "no id_token", "no_id_token")
			return
		}
		idToken, err := p.verifier.Verify(ctx, raw)
		if err != nil {
			failOIDCCallback(c, entClient, http.StatusUnauthorized, "invalid id_token", "invalid_id_token")
			return
		}
		var claims oidcClaims
		if err := idToken.Claims(&claims); err != nil {
			failOIDCCallback(c, entClient, http.StatusUnauthorized, "invalid claims", "invalid_claims")
			return
		}
		if subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(nonceCookie)) != 1 {
			failOIDCCallback(c, entClient, http.StatusUnauthorized, "invalid nonce", "invalid_nonce")
			return
		}
		if claims.Email == "" || !claims.EmailVerified {
			failOIDCCallback(c, entClient, http.StatusForbidden, "verified email required", "verified_email_required")
			return
		}
		claims.Email = strings.ToLower(strings.TrimSpace(claims.Email))
		// groups claim presence (vs value) decides whether role/groups sync
		var rawClaims map[string]any
		groups := []string{}
		groupsPresent := false
		var rawGroups any
		if err := idToken.Claims(&rawClaims); err == nil {
			rawGroups = rawClaims["groups"]
			if rawGroups != nil {
				groupsPresent = true
				if arr, ok := rawGroups.([]any); ok {
					for _, v := range arr {
						if s, ok := v.(string); ok {
							groups = append(groups, s)
						}
					}
				}
			}
		}
		sub := cfg.IssuerURL + "|" + claims.Sub
		u, err := linkOrProvision(c.Request.Context(), entClient, sub, claims, groups, groupsPresent)
		if err != nil {
			failOIDCCallback(c, entClient, http.StatusInternalServerError, "user provisioning failed", "user_provisioning_failed")
			return
		}
		role := "user"
		actorType := "user"
		if u.IsAdmin {
			role = "admin"
			actorType = "admin"
		}
		if isMobileOIDC(c) {
			audit.Record(c, entClient, audit.Event{
				ActorType: actorType, ActorID: itoa(int(u.ID)), ActorUsername: u.Login, ActorRole: role,
				AuthMethod: "oidc", Action: "auth.login.success", EntityType: "user", EntityID: itoa(int(u.ID)),
				Summary:  u.Login + " signed in with OIDC (mobile handoff)",
				Metadata: map[string]any{"provider": "oidc", "mobile": true},
			})
			clearOIDCCookies(c)
			if mobileStore == nil {
				redirectMobileAuthError(c, "mobile_code_failed")
				return
			}
			code, err := mobileStore.CreateMobileAuthCode(int64(u.ID))
			if err != nil {
				log.Printf("Failed to create mobile auth code: %v", err)
				redirectMobileAuthError(c, "mobile_code_failed")
				return
			}
			c.Header("Cache-Control", "no-store")
			c.Redirect(http.StatusFound, mobileAuthCallbackURL+"?code="+url.QueryEscape(code))
			return
		}
		audit.Record(c, entClient, audit.Event{
			ActorType: actorType, ActorID: itoa(int(u.ID)), ActorUsername: u.Login, ActorRole: role,
			AuthMethod: "oidc", Action: "auth.login.success", EntityType: "user", EntityID: itoa(int(u.ID)),
			Summary:  u.Login + " signed in with OIDC",
			Metadata: map[string]any{"provider": "oidc", "mobile": false},
		})
		clearOIDCCookies(c)
		SetSessionCookie(c, int64(u.ID))
		clearLegacySessionCookie(c)
		c.Redirect(http.StatusFound, "/")
	}
}

// MobileExchangeHandler trades a one-time OIDC handoff code for the normal
// signed gitlens_session_oidc credential. The code is the proof of login, so
// this endpoint is unauthenticated but strictly single-use and short-lived.
func MobileExchangeHandler(entClient *ent.Client, mobileStore *MobileAuthStore) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Header("Cache-Control", "no-store")
		var req struct {
			Code string `json:"code" form:"code"`
		}
		if err := c.ShouldBind(&req); err != nil || strings.TrimSpace(req.Code) == "" {
			audit.Record(c, entClient, audit.Event{
				ActorType: "anonymous", AuthMethod: "oidc", Action: "auth.mobile.exchange",
				Outcome: "failure", HTTPStatus: http.StatusBadRequest,
				Summary:  "mobile auth exchange failed: missing code",
				Metadata: map[string]any{"reason": "missing_code"},
			})
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_code"})
			return
		}
		userID, err := mobileStore.ConsumeMobileAuthCode(req.Code)
		if err != nil {
			if errors.Is(err, ErrInvalidMobileAuthCode) {
				audit.Record(c, entClient, audit.Event{
					ActorType: "anonymous", AuthMethod: "oidc", Action: "auth.mobile.exchange",
					Outcome: "denied", HTTPStatus: http.StatusBadRequest,
					Summary:  "mobile auth exchange rejected: invalid or used code",
					Metadata: map[string]any{"reason": "invalid_code"},
				})
				c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_code"})
				return
			}
			log.Printf("Failed to consume mobile auth code: %v", err)
			audit.Record(c, entClient, audit.Event{
				AuthMethod: "oidc", Action: "auth.mobile.exchange", Outcome: "failure",
				HTTPStatus: http.StatusInternalServerError, Summary: "mobile auth exchange failed",
				Metadata: map[string]any{"reason": "consume_error"},
			})
			c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error"})
			return
		}
		if entClient == nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error"})
			return
		}
		u, err := entClient.User.Get(c.Request.Context(), int(userID))
		if err != nil {
			if ent.IsNotFound(err) {
				audit.Record(c, entClient, audit.Event{
					ActorType: "anonymous", ActorID: itoa(int(userID)), AuthMethod: "oidc",
					Action: "auth.mobile.exchange", Outcome: "denied", HTTPStatus: http.StatusForbidden,
					Summary:  "mobile auth exchange rejected: inactive user",
					Metadata: map[string]any{"reason": "inactive_user"},
				})
				c.JSON(http.StatusForbidden, gin.H{"error": "inactive_user"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "server_error"})
			return
		}
		session, err := IssueSessionCookie(c, userID)
		if err != nil {
			log.Printf("Failed to issue mobile OIDC session: %v", err)
			audit.Record(c, entClient, audit.Event{
				ActorType: "user", ActorID: itoa(int(u.ID)), ActorUsername: u.Login, AuthMethod: "oidc",
				Action: "auth.mobile.exchange", Outcome: "failure", HTTPStatus: http.StatusInternalServerError,
				Summary: u.Login + " mobile auth exchange failed", Metadata: map[string]any{"reason": "session_error"},
			})
			c.JSON(http.StatusInternalServerError, gin.H{"error": "session_error"})
			return
		}
		role := "user"
		if u.IsAdmin {
			role = "admin"
		}
		audit.Record(c, entClient, audit.Event{
			ActorType: "user", ActorID: itoa(int(u.ID)), ActorUsername: u.Login, ActorRole: role,
			AuthMethod: "oidc", Action: "auth.mobile.exchange", EntityType: "user", EntityID: itoa(int(u.ID)),
			Summary: u.Login + " exchanged mobile OIDC handoff code for a session",
		})
		c.JSON(http.StatusOK, gin.H{"session": session})
	}
}

func LogoutHandler(clients ...*ent.Client) gin.HandlerFunc {
	var client *ent.Client
	if len(clients) > 0 {
		client = clients[0]
	}
	return func(c *gin.Context) {
		var actor *ent.User
		if client != nil {
			if uid, ok := GetUserIDFromSession(c); ok {
				actor, _ = client.User.Get(c.Request.Context(), int(uid))
			}
		}
		ev := audit.Event{ActorType: "anonymous", AuthMethod: "oidc", Action: "auth.logout",
			EntityType: "session", Summary: "User signed out of OIDC session"}
		if actor != nil {
			ev.ActorType = "user"
			ev.ActorID = itoa(actor.ID)
			ev.ActorUsername = actor.Login
			ev.ActorRole = "user"
			if actor.IsAdmin {
				ev.ActorRole = "admin"
			}
			ev.EntityID = itoa(actor.ID)
			ev.Summary = actor.Login + " signed out of OIDC session"
		}
		audit.Record(c, client, ev)
		ClearSessionCookie(c)
		clearLegacySessionCookie(c)
		cfg := LoadConfig()
		if cfg.IssuerURL != "" {
			c.Redirect(http.StatusFound, cfg.LogoutURL)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	}
}

func isAdminGroup(groups []string) bool {
	for _, g := range groups {
		if g == "admins" {
			return true
		}
	}
	return false
}

func linkOrProvision(ctx context.Context, client *ent.Client, sub string, claims oidcClaims, groups []string, groupsPresent bool) (*ent.User, error) {
	var groupsJSON string
	if groupsPresent {
		b, _ := json.Marshal(groups)
		groupsJSON = string(b)
	}
	// by oidc_sub
	if u, err := client.User.Query().Where(user.OidcSub(sub)).Only(ctx); err == nil {
		upd := client.User.UpdateOne(u).SetOidcEmail(claims.Email)
		if groupsPresent {
			upd = upd.SetGroups(groupsJSON).SetIsAdmin(isAdminGroup(groups))
		}
		if claims.Name != "" {
			upd = upd.SetName(claims.Name)
		}
		if uu, err := upd.Save(ctx); err == nil {
			return uu, nil
		}
		return u, nil
	}
	// by email (case-insensitive: we store lowercased)
	if u, err := client.User.Query().Where(user.OidcEmail(claims.Email)).Only(ctx); err == nil {
		upd := client.User.UpdateOne(u).SetOidcSub(sub)
		if groupsPresent {
			upd = upd.SetGroups(groupsJSON).SetIsAdmin(isAdminGroup(groups))
		}
		if uu, err := upd.Save(ctx); err == nil {
			return uu, nil
		}
		return u, nil
	}
	// by login (fallback for existing GitHub-OAuth accounts that have not
	// linked OIDC yet). Try the preferred username first, then the local part
	// of the email. Never touch AccessToken: the linked user keeps its GitHub
	// token, repositories and history.
	var loginCandidates []string
	if pn := strings.TrimSpace(claims.PreferredName); pn != "" {
		loginCandidates = append(loginCandidates, pn)
	}
	if i := strings.Index(claims.Email, "@"); i > 0 {
		if local := strings.TrimSpace(claims.Email[:i]); local != "" {
			loginCandidates = append(loginCandidates, local)
		}
	}
	for _, candidate := range loginCandidates {
		u, err := client.User.Query().Where(user.Login(candidate)).Only(ctx)
		if err != nil || u.OidcSub != "" || u.GithubID == demo.GithubID {
			continue
		}
		upd := client.User.UpdateOne(u).SetOidcSub(sub).SetOidcEmail(claims.Email)
		if groupsPresent {
			upd = upd.SetGroups(groupsJSON).SetIsAdmin(isAdminGroup(groups))
		}
		if claims.Name != "" {
			upd = upd.SetName(claims.Name)
		}
		if uu, err := upd.Save(ctx); err == nil {
			return uu, nil
		}
		return u, nil
	}
	// also try legacy? users without oidc_email but login matching email local part — fallback to none, provision
	// Provision new user. Need github_id unique — use negative random or derive from sub hash? Ent requires github_id unique.
	// Use a placeholder github_id based on existing max + random. Simplest: try incrementing from high value.
	// Find unused github_id
	var gid int64 = 9000000000 // high offset for oidc users
	for {
		_, err := client.User.Query().Where(user.GithubID(gid)).Only(ctx)
		if ent.IsNotFound(err) {
			break
		}
		gid++
	}
	login := claims.PreferredName
	if login == "" {
		login = claims.Name
	}
	if login == "" {
		if i := strings.Index(claims.Email, "@"); i > 0 {
			login = claims.Email[:i]
		} else {
			login = claims.Email
		}
	}
	// ensure login uniqueness by suffixing if needed
	baseLogin := login
	for i := 2; ; i++ {
		_, err := client.User.Query().Where(user.Login(login)).Only(ctx)
		if ent.IsNotFound(err) {
			break
		}
		login = baseLogin + "-" + itoa(i)
		if i > 100 {
			break
		}
	}
	create := client.User.Create().
		SetGithubID(gid).
		SetLogin(login).
		SetAccessToken("oidc").
		SetOidcSub(sub).
		SetOidcEmail(claims.Email)
	if groupsPresent {
		create = create.SetGroups(groupsJSON).SetIsAdmin(isAdminGroup(groups))
	} else {
		// no groups claim: keep default is_admin logic below (first user admin)
	}
	if claims.Name != "" {
		create = create.SetName(claims.Name)
	}
	// first user becomes admin (single-admin by design) if no groups claim present
	count, _ := client.User.Query().Where(user.GithubIDNEQ(demo.GithubID)).Count(ctx)
	if count == 0 && !groupsPresent {
		create = create.SetIsAdmin(true)
	}
	return create.Save(ctx)
}

func itoa(i int) string {
	if i == 0 {
		return "0"
	}
	var b [20]byte
	p := len(b)
	for n := i; n > 0; n /= 10 {
		p--
		b[p] = byte('0' + n%10)
	}
	return string(b[p:])
}
