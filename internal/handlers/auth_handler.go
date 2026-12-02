package handlers

import (
	"errors"
	"net/http"
	"net/url"

	"github.com/adeebaharoon0807/MergeMind/internal/auth"
	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/handlers/dto"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/gin-gonic/gin"
)

func (d *Dashboard) redirectURI() string {
	return d.Config.PublicURL + "/auth/github/callback"
}

func (d *Dashboard) setSessionCookie(c *gin.Context, value string, maxAge int) {
	http.SetCookie(c.Writer, &http.Cookie{
		Name:     middleware.SessionCookie,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   d.Config.SecureCookies,
		SameSite: http.SameSiteLaxMode,
	})
}

// login sends the browser to GitHub to authorize the App.
func (d *Dashboard) login(c *gin.Context) {
	state, err := d.States.Issue(c.Request.Context())
	if err != nil {
		d.internalError(c, "could not issue OAuth state", err)
		return
	}
	q := url.Values{"client_id": {d.Config.ClientID}, "redirect_uri": {d.redirectURI()}, "state": {state}}
	c.Redirect(http.StatusFound, d.Config.WebURL+"/login/oauth/authorize?"+q.Encode())
}

// callback finishes the login GitHub redirected back from.
func (d *Dashboard) callback(c *gin.Context) {
	ctx := c.Request.Context()
	if e := c.Query("error"); e != "" {
		// The user declined, or GitHub refused; let the dashboard say so.
		c.Redirect(http.StatusFound, d.Config.Origin+"/?login_error="+url.QueryEscape(e))
		return
	}

	ok, err := d.States.Consume(ctx, c.Query("state"))
	if err != nil {
		d.internalError(c, "could not check OAuth state", err)
		return
	}
	if !ok {
		respondError(c, http.StatusBadRequest, "Login link expired or was already used; start again")
		return
	}
	code := c.Query("code")
	if code == "" {
		respondError(c, http.StatusBadRequest, "Missing authorization code")
		return
	}

	token, err := github.ExchangeCode(ctx, d.HTTP, d.Config.WebURL, d.Config.ClientID, d.Config.ClientSecret, code, d.redirectURI())
	if errors.Is(err, github.ErrBadVerificationCode) {
		respondError(c, http.StatusBadRequest, "Login code expired or was already used; start again")
		return
	}
	if err != nil {
		d.internalError(c, "OAuth code exchange failed", err)
		return
	}

	ghUser, err := github.NewUserClient(token.AccessToken, d.Config.APIURL, d.HTTP).GetUser(ctx)
	if err != nil {
		d.internalError(c, "could not load GitHub user", err)
		return
	}
	user := models.User{GitHubID: ghUser.ID, Login: ghUser.Login, AvatarURL: ghUser.AvatarURL}
	if err := d.Store.UpsertUser(ctx, &user); err != nil {
		d.internalError(c, "could not save user", err)
		return
	}

	id, err := d.Sessions.Create(ctx, &auth.Session{
		UserID: user.ID, GitHubUserID: user.GitHubID, Login: user.Login, AvatarURL: user.AvatarURL,
		Token: token.AccessToken,
	})
	if err != nil {
		d.internalError(c, "could not create session", err)
		return
	}
	d.setSessionCookie(c, id, int(auth.SessionLifetime.Seconds()))
	d.Log.Info("user logged in", "user_id", user.ID, "login", user.Login)
	c.Redirect(http.StatusFound, d.Config.Origin+"/")
}

func (d *Dashboard) logout(c *gin.Context) {
	id, _ := c.Cookie(middleware.SessionCookie)
	if err := d.Sessions.Delete(c.Request.Context(), id); err != nil {
		d.internalError(c, "could not delete session", err)
		return
	}
	d.setSessionCookie(c, "", -1)
	c.Status(http.StatusNoContent)
}

func (d *Dashboard) me(c *gin.Context) {
	sess := middleware.Session(c)
	access := middleware.Access(c)

	out := dto.Me{
		User:          dto.User{ID: sess.UserID, Login: sess.Login, AvatarURL: sess.AvatarURL},
		Installations: []dto.Installation{},
	}
	for _, ia := range access.Installations {
		out.Installations = append(out.Installations, dto.Installation{
			ID: ia.InstallationID, AccountLogin: ia.AccountLogin, AccountType: ia.AccountType,
			Status: ia.Status, RepositoryCount: len(ia.Repos),
		})
	}
	respondSuccess(c, http.StatusOK, out)
}
