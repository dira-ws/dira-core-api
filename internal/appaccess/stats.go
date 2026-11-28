package appaccess

import (
	"context"
	"sort"
	"time"

	"github.com/kgtech-org/dira-core-api/pkg/apperr"
)

// maxScan borne ce que la console relit pour compter.
//
// ⚠️ LES CHIFFRES SE CALCULENT ICI, PAS DANS UN PIPELINE MONGO. Ce sont des
// téléchargements de builds de TEST : quelques centaines par mois. Les
// compter en Go se teste sans base, et un plafond dit franchement quand il
// est atteint (`truncated`) au lieu de rendre un total faux.
const maxScan = 200_000

// recentCount : combien de derniers téléchargements la console liste.
const recentCount = 20

// CodeView est un code tel que la console le gère.
type CodeView struct {
	ID        string     `json:"id"`
	Label     string     `json:"label"`
	Code      string     `json:"code"`
	Note      string     `json:"note,omitempty"`
	Active    bool       `json:"active"`
	CreatedAt time.Time  `json:"created_at"`
	CreatedBy string     `json:"created_by,omitempty"`
	RevokedAt *time.Time `json:"revoked_at,omitempty"`
	// Depuis la création du code.
	Downloads      int        `json:"downloads"`
	Testers        int        `json:"testers"`
	LastDownloadAt *time.Time `json:"last_download_at,omitempty"`
}

// CodesResponse : `GET /admin/app-access/codes`.
type CodesResponse struct {
	Codes     []CodeView `json:"codes"`
	Truncated bool       `json:"truncated"`
}

func view(c Code) CodeView {
	return CodeView{
		ID: c.ID.Hex(), Label: c.Label, Code: c.Code, Note: c.Note, Active: c.Active(),
		CreatedAt: c.CreatedAt, CreatedBy: c.CreatedBy, RevokedAt: c.RevokedAt,
	}
}

// List rend tous les codes, avec leurs chiffres depuis toujours.
func (s *Service) List(ctx context.Context) (*CodesResponse, error) {
	codes, err := s.store.Codes(ctx)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	downloads, err := s.store.Downloads(ctx, time.Time{}, maxScan)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return listCodes(codes, downloads), nil
}

func listCodes(codes []Code, downloads []Download) *CodesResponse {
	type tally struct {
		n        int
		sessions map[string]struct{}
		last     time.Time
	}
	by := map[string]*tally{}
	for _, d := range downloads {
		t := by[d.CodeID]
		if t == nil {
			t = &tally{sessions: map[string]struct{}{}}
			by[d.CodeID] = t
		}
		t.n++
		if d.Session != "" {
			t.sessions[d.Session] = struct{}{}
		}
		if d.At.After(t.last) {
			t.last = d.At
		}
	}
	out := &CodesResponse{Codes: make([]CodeView, 0, len(codes)), Truncated: len(downloads) >= maxScan}
	for _, c := range codes {
		v := view(c)
		if t := by[v.ID]; t != nil {
			v.Downloads, v.Testers = t.n, len(t.sessions)
			last := t.last
			v.LastDownloadAt = &last
		}
		out.Codes = append(out.Codes, v)
	}
	return out
}

// Stats : `GET /admin/app-access/downloads?days=30`.
type Stats struct {
	Days  int       `json:"days"`
	Since time.Time `json:"since"`
	Until time.Time `json:"until"`
	Total int       `json:"total"`
	// Android : des APK servis. IOS : des OUVERTURES du lien TestFlight —
	// pas des installations, qui se passent chez Apple.
	Android int `json:"android"`
	IOS     int `json:"ios"`
	// Testers : des NAVIGATEURS distincts (une session par saisie du code).
	Testers   int              `json:"testers"`
	Truncated bool             `json:"truncated"`
	Codes     []CodeStats      `json:"codes"`
	Apps      []AppStats       `json:"apps"`
	Daily     []DayStats       `json:"daily"`
	Recent    []RecentDownload `json:"recent"`
}

type CodeStats struct {
	CodeID  string `json:"code_id"`
	Label   string `json:"label"`
	Active  bool   `json:"active"`
	Total   int    `json:"total"`
	Android int    `json:"android"`
	IOS     int    `json:"ios"`
	Testers int    `json:"testers"`
	// Apps : téléchargements par application (`client`, `driver`…).
	Apps map[string]int `json:"apps"`
}

type AppStats struct {
	App     string `json:"app"`
	Total   int    `json:"total"`
	Android int    `json:"android"`
	IOS     int    `json:"ios"`
	// Versions : les APK servis, par build, le plus récent d'abord.
	Versions []VersionStats `json:"versions"`
}

type VersionStats struct {
	Version string `json:"version"`
	Build   int64  `json:"build"`
	Count   int    `json:"count"`
}

// DayStats : un jour UTC (`2026-11-28`), ZÉRO compris — une courbe à trous
// cacherait les jours sans rien.
type DayStats struct {
	Day     string `json:"day"`
	Android int    `json:"android"`
	IOS     int    `json:"ios"`
}

type RecentDownload struct {
	At       time.Time `json:"at"`
	CodeID   string    `json:"code_id"`
	Label    string    `json:"label"`
	App      string    `json:"app"`
	Platform string    `json:"platform"`
	Version  string    `json:"version,omitempty"`
	Build    int64     `json:"build,omitempty"`
}

// Bornes de la période demandée.
const (
	DefaultDays = 30
	MaxDays     = 365
)

// Stats compte les `days` derniers jours UTC, aujourd'hui compris.
func (s *Service) Stats(ctx context.Context, days int) (*Stats, error) {
	if days < 1 || days > MaxDays {
		return nil, apperr.Validation("days must be between 1 and 365").
			WithMeta(map[string]any{"fields": []string{"days"}})
	}
	now := s.now()
	since := startOfDay(now).AddDate(0, 0, -(days - 1))
	codes, err := s.store.Codes(ctx)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	downloads, err := s.store.Downloads(ctx, since, maxScan)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	return summarize(codes, downloads, days, since, now), nil
}

func startOfDay(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

const dayLayout = "2006-01-02"

// summarize est PURE : les téléchargements arrivent du plus récent au plus
// ancien, comme la base les rend.
func summarize(codes []Code, downloads []Download, days int, since, now time.Time) *Stats {
	out := &Stats{
		Days: days, Since: since, Until: now, Truncated: len(downloads) >= maxScan,
		Codes: []CodeStats{}, Apps: []AppStats{}, Recent: []RecentDownload{},
	}

	labels := make(map[string]Code, len(codes))
	for _, c := range codes {
		labels[c.ID.Hex()] = c
	}

	byCode := map[string]*CodeStats{}
	codeSessions := map[string]map[string]struct{}{}
	byApp := map[string]*AppStats{}
	type versionKey struct {
		app, version string
		build        int64
	}
	byVersion := map[versionKey]int{}
	byDay := map[string]*DayStats{}
	allSessions := map[string]struct{}{}

	for _, d := range downloads {
		out.Total++
		cs := byCode[d.CodeID]
		if cs == nil {
			c := labels[d.CodeID]
			cs = &CodeStats{CodeID: d.CodeID, Label: c.Label, Active: c.Active() && !c.ID.IsZero(),
				Apps: map[string]int{}}
			byCode[d.CodeID] = cs
			codeSessions[d.CodeID] = map[string]struct{}{}
		}
		as := byApp[d.App]
		if as == nil {
			as = &AppStats{App: d.App, Versions: []VersionStats{}}
			byApp[d.App] = as
		}
		day := d.At.UTC().Format(dayLayout)
		ds := byDay[day]
		if ds == nil {
			ds = &DayStats{Day: day}
			byDay[day] = ds
		}

		cs.Total++
		cs.Apps[d.App]++
		as.Total++
		if d.Platform == PlatformIOS {
			out.IOS++
			cs.IOS++
			as.IOS++
			ds.IOS++
		} else {
			out.Android++
			cs.Android++
			as.Android++
			ds.Android++
			byVersion[versionKey{d.App, d.Version, d.Build}]++
		}
		if d.Session != "" {
			codeSessions[d.CodeID][d.Session] = struct{}{}
			allSessions[d.Session] = struct{}{}
		}
		if len(out.Recent) < recentCount {
			out.Recent = append(out.Recent, RecentDownload{
				At: d.At, CodeID: d.CodeID, Label: labels[d.CodeID].Label, App: d.App,
				Platform: d.Platform, Version: d.Version, Build: d.Build,
			})
		}
	}
	out.Testers = len(allSessions)

	// Les codes ACTIFS figurent même sans téléchargement : un groupe qui n'a
	// rien installé est précisément ce qu'on cherche.
	for _, c := range codes {
		id := c.ID.Hex()
		if _, ok := byCode[id]; !ok && c.Active() {
			byCode[id] = &CodeStats{CodeID: id, Label: c.Label, Active: true, Apps: map[string]int{}}
		}
	}
	for id, cs := range byCode {
		cs.Testers = len(codeSessions[id])
		out.Codes = append(out.Codes, *cs)
	}
	sort.Slice(out.Codes, func(i, j int) bool {
		if out.Codes[i].Total != out.Codes[j].Total {
			return out.Codes[i].Total > out.Codes[j].Total
		}
		return out.Codes[i].Label < out.Codes[j].Label
	})

	for k, n := range byVersion {
		as := byApp[k.app]
		as.Versions = append(as.Versions, VersionStats{Version: k.version, Build: k.build, Count: n})
	}
	for _, as := range byApp {
		sort.Slice(as.Versions, func(i, j int) bool { return as.Versions[i].Build > as.Versions[j].Build })
		out.Apps = append(out.Apps, *as)
	}
	sort.Slice(out.Apps, func(i, j int) bool {
		if out.Apps[i].Total != out.Apps[j].Total {
			return out.Apps[i].Total > out.Apps[j].Total
		}
		return out.Apps[i].App < out.Apps[j].App
	})

	out.Daily = make([]DayStats, 0, days)
	for d := 0; d < days; d++ {
		day := since.AddDate(0, 0, d).Format(dayLayout)
		if ds := byDay[day]; ds != nil {
			out.Daily = append(out.Daily, *ds)
		} else {
			out.Daily = append(out.Daily, DayStats{Day: day})
		}
	}
	return out
}
