package appaccess

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/kgtech-org/dira-core-api/pkg/apperr"
	"github.com/kgtech-org/dira-core-api/pkg/middleware"
)

// memStore est le Store en mémoire, fidèle aux deux règles de la base qui
// comptent ici : le code unique (révoqués compris) et l'ordre du plus récent.
type memStore struct {
	codes     []Code
	downloads []Download
}

func (m *memStore) InsertCode(_ context.Context, c *Code) error {
	for _, x := range m.codes {
		if x.Code == c.Code {
			return ErrDuplicateCode
		}
	}
	c.ID = primitive.NewObjectID()
	m.codes = append(m.codes, *c)
	return nil
}

func (m *memStore) Codes(context.Context) ([]Code, error) {
	out := make([]Code, len(m.codes))
	for i := range m.codes {
		out[len(m.codes)-1-i] = m.codes[i]
	}
	return out, nil
}

func (m *memStore) Revoke(_ context.Context, id primitive.ObjectID, actor string, at time.Time) (*Code, error) {
	for i := range m.codes {
		if m.codes[i].ID == id {
			if m.codes[i].RevokedAt == nil {
				m.codes[i].RevokedAt, m.codes[i].RevokedBy = &at, actor
			}
			c := m.codes[i]
			return &c, nil
		}
	}
	return nil, ErrCodeNotFound
}

func (m *memStore) CodeExists(_ context.Context, id primitive.ObjectID) (bool, error) {
	for _, c := range m.codes {
		if c.ID == id {
			return true, nil
		}
	}
	return false, nil
}

func (m *memStore) InsertDownload(_ context.Context, d *Download) error {
	d.ID = primitive.NewObjectID()
	m.downloads = append(m.downloads, *d)
	return nil
}

func (m *memStore) Downloads(_ context.Context, since time.Time, limit int) ([]Download, error) {
	out := []Download{}
	for i := len(m.downloads) - 1; i >= 0 && len(out) < limit; i-- {
		if since.IsZero() || !m.downloads[i].At.Before(since) {
			out = append(out, m.downloads[i])
		}
	}
	return out, nil
}

// audited retient les actions, et vérifie que le CODE n'est jamais recopié
// au journal.
type audited struct {
	t       *testing.T
	actions []string
}

func (a *audited) Record(_ context.Context, action, _, _ string, before, after any) {
	a.actions = append(a.actions, action)
	for _, side := range []any{before, after} {
		if m, ok := side.(map[string]any); ok {
			assert.NotContains(a.t, m, "code", "le code ne va pas au journal")
		}
	}
}

func newService(t *testing.T, at time.Time) (*Service, *memStore, *audited) {
	st, au := &memStore{}, &audited{t: t}
	s := NewService(st, au)
	s.now = func() time.Time { return at }
	return s, st, au
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	require.Error(t, err)
	return apperr.From(err).Code
}

var noon = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func TestAGeneratedCodeIsShortAndUnambiguous(t *testing.T) {
	for range 200 {
		c, err := GenerateCode()
		require.NoError(t, err)
		require.Len(t, c, len("dira-")+8)
		assert.True(t, codeRe.MatchString(c), c)
		assert.NotContains(t, c[5:], "0")
		assert.NotContains(t, c[5:], "o")
		assert.NotContains(t, c[5:], "1")
		assert.NotContains(t, c[5:], "l")
		assert.NotContains(t, c[5:], "i")
	}
}

func TestCreateDrawsACodeWhenNoneIsGiven(t *testing.T) {
	s, st, au := newService(t, noon)
	c, err := s.Create(context.Background(), "admin1", CreateRequest{Label: "  Tchad  "})
	require.NoError(t, err)
	assert.Equal(t, "Tchad", c.Label)
	assert.True(t, strings.HasPrefix(c.Code, "dira-"))
	assert.True(t, c.Active())
	assert.Equal(t, "admin1", c.CreatedBy)
	assert.Len(t, st.codes, 1)
	assert.Equal(t, []string{"app_access.code_created"}, au.actions)
}

// Un code déjà distribué se reprend tel quel, et la casse ou les espaces
// d'une saisie ne font pas un autre code.
func TestCreateKeepsAGivenCodeNormalized(t *testing.T) {
	s, _, _ := newService(t, noon)
	c, err := s.Create(context.Background(), "a", CreateRequest{Label: "Code commun", Code: "  DIRA-Exemple42 "})
	require.NoError(t, err)
	assert.Equal(t, "dira-exemple42", c.Code)
}

func TestCreateRefusesWhatCannotBeDictated(t *testing.T) {
	s, _, _ := newService(t, noon)
	for _, bad := range []string{"abc", "dira exemple", "dira_exemple", "-diraexemple", "dira-éxemple",
		strings.Repeat("a", 41)} {
		_, err := s.Create(context.Background(), "a", CreateRequest{Label: "x", Code: bad})
		assert.Equal(t, "app_code_invalid", codeOf(t, err), bad)
	}
	_, err := s.Create(context.Background(), "a", CreateRequest{Label: "   "})
	assert.Equal(t, "validation_failed", codeOf(t, err))
}

// ⚠️ Un code révoqué reste PRIS : le redonner rouvrirait la page à l'ancien
// groupe.
func TestARevokedCodeCannotBeGivenAgain(t *testing.T) {
	s, _, _ := newService(t, noon)
	c, err := s.Create(context.Background(), "a", CreateRequest{Label: "Togo", Code: "dira-essai01"})
	require.NoError(t, err)
	_, err = s.Revoke(context.Background(), "a", c.ID.Hex())
	require.NoError(t, err)
	_, err = s.Create(context.Background(), "a", CreateRequest{Label: "Autre", Code: "dira-essai01"})
	assert.Equal(t, "app_code_taken", codeOf(t, err))
}

func TestRevokeIsIdempotentAndHidesTheCodeFromTheSite(t *testing.T) {
	s, _, au := newService(t, noon)
	keep, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Tchad"})
	gone, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Togo"})

	first, err := s.Revoke(context.Background(), "a", gone.ID.Hex())
	require.NoError(t, err)
	s.now = func() time.Time { return noon.Add(time.Hour) }
	again, err := s.Revoke(context.Background(), "b", gone.ID.Hex())
	require.NoError(t, err)
	assert.Equal(t, *first.RevokedAt, *again.RevokedAt, "rejouer ne déplace pas la date")
	assert.Equal(t, "a", again.RevokedBy)

	active, err := s.Active(context.Background())
	require.NoError(t, err)
	require.Len(t, active, 1)
	assert.Equal(t, keep.ID.Hex(), active[0].ID)
	assert.Contains(t, au.actions, "app_access.code_revoked")

	_, err = s.Revoke(context.Background(), "a", "pas-un-id")
	assert.Equal(t, "app_code_not_found", codeOf(t, err))
	_, err = s.Revoke(context.Background(), "a", primitive.NewObjectID().Hex())
	assert.Equal(t, "app_code_not_found", codeOf(t, err))
}

func TestRecordCountsOnlyWhatPointsAtAKnownCode(t *testing.T) {
	s, st, _ := newService(t, noon)
	c, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Tchad"})

	ok := DownloadRequest{CodeID: c.ID.Hex(), App: "driver", Platform: PlatformAndroid,
		Version: "0.0.4", Build: 26110201, Session: "sEsSiOn_0123"}
	require.NoError(t, s.Record(context.Background(), ok))
	require.Len(t, st.downloads, 1)
	assert.Equal(t, noon, st.downloads[0].At)

	unknown := ok
	unknown.CodeID = primitive.NewObjectID().Hex()
	assert.Equal(t, "app_code_not_found", codeOf(t, s.Record(context.Background(), unknown)))

	badApp := ok
	badApp.App = "../driver"
	assert.Equal(t, "validation_failed", codeOf(t, s.Record(context.Background(), badApp)))

	badSession := ok
	badSession.Session = "a b"
	assert.Equal(t, "validation_failed", codeOf(t, s.Record(context.Background(), badSession)))

	// Révoqué entre la vérification du site et la déclaration : le fichier
	// est parti, il est compté.
	_, _ = s.Revoke(context.Background(), "a", c.ID.Hex())
	require.NoError(t, s.Record(context.Background(), ok))
	assert.Len(t, st.downloads, 2)
}

func TestSummarizeSplitsByCodeAppPlatformAndDay(t *testing.T) {
	s, st, _ := newService(t, noon)
	td, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Tchad"})
	tg, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Togo"})
	idle, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Investisseurs"})
	old, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Ancien"})
	_, _ = s.Revoke(context.Background(), "a", old.ID.Hex())

	add := func(code *Code, app, platform, version string, build int64, session string, at time.Time) {
		st.downloads = append(st.downloads, Download{CodeID: code.ID.Hex(), App: app,
			Platform: platform, Version: version, Build: build, Session: session, At: at})
	}
	// Hors période (31 jours avant aujourd'hui) : ignoré.
	add(td, "driver", PlatformAndroid, "0.0.3", 3, "s1", noon.AddDate(0, 0, -31))
	add(td, "driver", PlatformAndroid, "0.0.3", 3, "s1", noon.AddDate(0, 0, -2))
	add(td, "driver", PlatformAndroid, "0.0.4", 4, "s1", noon.AddDate(0, 0, -1))
	add(td, "driver", PlatformAndroid, "0.0.4", 4, "s2", noon)
	add(td, "client", PlatformIOS, "", 0, "s2", noon)
	add(tg, "client", PlatformAndroid, "1.0.0", 7, "", noon)

	got, err := s.Stats(context.Background(), 30)
	require.NoError(t, err)

	assert.Equal(t, 5, got.Total)
	assert.Equal(t, 4, got.Android)
	assert.Equal(t, 1, got.IOS)
	assert.Equal(t, 2, got.Testers, "une session vide n'est pas un testeur")
	assert.Equal(t, time.Date(2026, 10, 30, 0, 0, 0, 0, time.UTC), got.Since)

	require.Len(t, got.Codes, 3, "le code révoqué sans téléchargement dans la période disparaît")
	assert.Equal(t, "Tchad", got.Codes[0].Label)
	assert.Equal(t, 4, got.Codes[0].Total)
	assert.Equal(t, 2, got.Codes[0].Testers)
	assert.Equal(t, map[string]int{"driver": 3, "client": 1}, got.Codes[0].Apps)
	assert.Equal(t, "Togo", got.Codes[1].Label)
	assert.Equal(t, idle.ID.Hex(), got.Codes[2].CodeID, "un groupe qui n'a rien installé figure")
	assert.Zero(t, got.Codes[2].Total)

	require.Len(t, got.Apps, 2)
	assert.Equal(t, "driver", got.Apps[0].App)
	assert.Equal(t, []VersionStats{{"0.0.4", 4, 2}, {"0.0.3", 3, 1}}, got.Apps[0].Versions)
	assert.Equal(t, 1, got.Apps[1].IOS)
	assert.Equal(t, []VersionStats{{"1.0.0", 7, 1}}, got.Apps[1].Versions,
		"une ouverture TestFlight n'a pas de version")

	require.Len(t, got.Daily, 30)
	assert.Equal(t, "2026-10-30", got.Daily[0].Day)
	assert.Equal(t, DayStats{Day: "2026-11-28", Android: 2, IOS: 1}, got.Daily[29])
	assert.Equal(t, DayStats{Day: "2026-11-25"}, got.Daily[26], "un jour sans rien vaut zéro")

	require.Len(t, got.Recent, 5)
	assert.Equal(t, "Tchad", got.Recent[len(got.Recent)-1].Label)
	assert.False(t, got.Truncated)

	_, err = s.Stats(context.Background(), 0)
	assert.Equal(t, "validation_failed", codeOf(t, err))
	_, err = s.Stats(context.Background(), 366)
	assert.Equal(t, "validation_failed", codeOf(t, err))
}

func TestListCountsEachCodeSinceItsCreation(t *testing.T) {
	s, st, _ := newService(t, noon)
	td, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Tchad"})
	_, _ = s.Create(context.Background(), "a", CreateRequest{Label: "Togo"})
	for i, sess := range []string{"s1", "s1", "s2"} {
		st.downloads = append(st.downloads, Download{CodeID: td.ID.Hex(), App: "driver",
			Platform: PlatformAndroid, Session: sess, At: noon.AddDate(0, -i, 0)})
	}
	got, err := s.List(context.Background())
	require.NoError(t, err)
	require.Len(t, got.Codes, 2)
	assert.Equal(t, "Togo", got.Codes[0].Label, "le plus récent d'abord")
	assert.Zero(t, got.Codes[0].Downloads)
	assert.Nil(t, got.Codes[0].LastDownloadAt)
	assert.Equal(t, 3, got.Codes[1].Downloads)
	assert.Equal(t, 2, got.Codes[1].Testers)
	assert.Equal(t, noon, *got.Codes[1].LastDownloadAt)
}

// ⚠️ LES ROUTES DU SITE NE S'OUVRENT QU'AVEC SON SECRET, et son corps est lu
// avec tolérance : une clé ajoutée demain par le site ne doit pas faire perdre
// le compte en silence.
func TestTheSiteRoutesNeedTheirOwnSecret(t *testing.T) {
	s, st, _ := newService(t, noon)
	c, _ := s.Create(context.Background(), "a", CreateRequest{Label: "Tchad"})
	r := chi.NewRouter()
	NewHandler(s).MountSite(r, middleware.Service("secret-de-test"))

	call := func(method, path, token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w
	}

	assert.Equal(t, http.StatusUnauthorized, call("GET", "/internal/app-access/codes", "", "").Code)
	assert.Equal(t, http.StatusUnauthorized, call("GET", "/internal/app-access/codes", "autre", "").Code)

	w := call("GET", "/internal/app-access/codes", "secret-de-test", "")
	require.Equal(t, http.StatusOK, w.Code)
	assert.Contains(t, w.Body.String(), c.Code)

	body := `{"code_id":"` + c.ID.Hex() + `","app":"lite","platform":"ios","demain":"une clé de plus"}`
	assert.Equal(t, http.StatusNoContent,
		call("POST", "/internal/app-access/downloads", "secret-de-test", body).Code)
	require.Len(t, st.downloads, 1)
	assert.Equal(t, PlatformIOS, st.downloads[0].Platform)

	bad := `{"code_id":"` + c.ID.Hex() + `","app":"lite","platform":"windows"}`
	assert.Equal(t, http.StatusUnprocessableEntity,
		call("POST", "/internal/app-access/downloads", "secret-de-test", bad).Code)
}
