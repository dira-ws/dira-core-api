package appaccess

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"

	"github.com/kgtech-org/dira-core-api/pkg/apperr"
	"github.com/kgtech-org/dira-core-api/pkg/auth"
	"github.com/kgtech-org/dira-core-api/pkg/httpx"
	"github.com/kgtech-org/dira-core-api/pkg/middleware"
)

type Handler struct{ svc *Service }

func NewHandler(svc *Service) *Handler { return &Handler{svc: svc} }

// Mount pose les routes de la console.
//
// ⚠️ PORTÉE `core` : les apps de test servent les deux métiers, et la page
// n'appartient à aucun pays — un code se donne à un groupe, où qu'il soit.
func (h *Handler) Mount(r chi.Router, authMW func(http.Handler) http.Handler) {
	r.Group(func(g chi.Router) {
		g.Use(authMW, middleware.RequireRole(auth.RoleAdmin),
			middleware.RequireScope(auth.ScopeCore))
		g.Get("/admin/app-access/codes", h.list)
		g.Post("/admin/app-access/codes", h.create)
		g.Post("/admin/app-access/codes/{id}/revoke", h.revoke)
		g.Get("/admin/app-access/downloads", h.stats)
	})
}

// MountSite pose ce que le SITE vient chercher.
//
// ⚠️ UN SECRET À PART, pas le jeton de service des verticales : le site est
// l'hôte public de la plateforme. S'il fuit, il ne doit ouvrir que ces deux
// routes — lire les codes de la page, déclarer un téléchargement —, et
// jamais débiter un portefeuille.
func (h *Handler) MountSite(r chi.Router, siteMW func(http.Handler) http.Handler) {
	r.With(siteMW).Get("/internal/app-access/codes", h.active)
	r.With(siteMW).Post("/internal/app-access/downloads", h.record)
}

func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	out, err := h.svc.List(r.Context())
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request) {
	var req CreateRequest
	if err := httpx.Decode(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	actor, _ := auth.UserFromContext(r.Context())
	c, err := h.svc.Create(r.Context(), actor, req)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusCreated, view(*c))
}

func (h *Handler) revoke(w http.ResponseWriter, r *http.Request) {
	actor, _ := auth.UserFromContext(r.Context())
	c, err := h.svc.Revoke(r.Context(), actor, chi.URLParam(r, "id"))
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, view(*c))
}

// GET /admin/app-access/downloads[?days=30]
func (h *Handler) stats(w http.ResponseWriter, r *http.Request) {
	days := DefaultDays
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			httpx.Error(w, r, apperr.Validation("days must be an integer").
				WithMeta(map[string]any{"fields": []string{"days"}}))
			return
		}
		days = n
	}
	out, err := h.svc.Stats(r.Context(), days)
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, out)
}

// GET /internal/app-access/codes — les codes ACTIFS, que le site compare à
// ce qu'on saisit.
func (h *Handler) active(w http.ResponseWriter, r *http.Request) {
	codes, err := h.svc.Active(r.Context())
	if err != nil {
		httpx.Error(w, r, err)
		return
	}
	httpx.JSON(w, http.StatusOK, map[string]any{"codes": codes})
}

// POST /internal/app-access/downloads — le site déclare ce qu'il a servi.
//
// ⚠️ `DecodeService` : l'appelant est un logiciel qui se déploie à son rythme.
// Une clé qu'il ajouterait demain ne doit pas faire perdre le compte en
// silence — personne ne lit la réponse.
func (h *Handler) record(w http.ResponseWriter, r *http.Request) {
	var req DownloadRequest
	if err := httpx.DecodeService(r, &req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	if err := h.svc.Record(r.Context(), req); err != nil {
		httpx.Error(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
