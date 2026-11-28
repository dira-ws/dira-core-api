// Package appaccess garde les CODES D'ACCÈS de la page des applications de
// test (`dira.llc/apps`) et compte ce qui s'y télécharge.
//
// La page distribue les builds de test — branchés sur la recette — à des
// testeurs qui ne sont pas des comptes de la plateforme : un chauffeur
// d'essai au Tchad, un investisseur, une équipe partenaire. Ils reçoivent un
// CODE, pas un identifiant.
//
// ⚠️ UN CODE PAR GROUPE, ET NON UN CODE POUR TOUS. Avec un seul code, deux
// questions restaient sans réponse : « qui a installé la nouvelle version ? »
// et « comment retirer l'accès à un groupe sans couper les autres ? ».
// Changer l'unique code déconnectait tout le monde. Désormais :
//   - chaque téléchargement porte le code qui l'a ouvert ;
//   - RÉVOQUER un code ne coupe que son groupe.
//
// ⚠️ LE SITE N'EST PAS UNE APPLICATION DE LA PLATEFORME. Il lit la liste des
// codes actifs et déclare les téléchargements par deux routes internes,
// gardées par un secret À LUI (`CORE_APPS_ACCESS_TOKEN`), distinct du jeton
// de service des verticales. Le site est l'hôte public : un secret volé chez
// lui ne doit ouvrir que ces deux routes, jamais les portefeuilles.
package appaccess

import (
	"context"
	"crypto/rand"
	"errors"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/kgtech-org/dira-core-api/pkg/apperr"
)

// Collections MongoDB du module.
const (
	CollectionCodes     = "app_access_codes"
	CollectionDownloads = "app_downloads"
)

// Les plateformes d'un téléchargement.
const (
	// PlatformAndroid : l'APK, servi par le site depuis le stockage privé.
	PlatformAndroid = "android"
	// PlatformIOS : l'OUVERTURE du lien TestFlight depuis la page.
	//
	// ⚠️ CE N'EST PAS UNE INSTALLATION. TestFlight vit chez Apple ; le site
	// ne voit que le clic qui y mène. Le chiffre se lit « ouvertures du lien »,
	// et la console le dit.
	PlatformIOS = "ios"
)

// Code est un code d'accès remis à un groupe de testeurs.
type Code struct {
	ID primitive.ObjectID `bson:"_id,omitempty"`
	// Label nomme le GROUPE (« Chauffeurs d'essai — Tchad »). C'est lui que la
	// console affiche partout, pas le code.
	Label string `bson:"label"`
	// Code est ce que le testeur saisit, en minuscules.
	//
	// ⚠️ UNIQUE POUR TOUJOURS, révoqués compris (index unique). Redonner un
	// code révoqué à un autre groupe rouvrirait la page à l'ancien.
	Code      string     `bson:"code"`
	Note      string     `bson:"note,omitempty"`
	CreatedAt time.Time  `bson:"created_at"`
	CreatedBy string     `bson:"created_by,omitempty"`
	RevokedAt *time.Time `bson:"revoked_at,omitempty"`
	RevokedBy string     `bson:"revoked_by,omitempty"`
}

// Active : le code ouvre-t-il encore la page ?
func (c Code) Active() bool { return c.RevokedAt == nil }

// Download est un téléchargement servi par la page.
type Download struct {
	ID       primitive.ObjectID `bson:"_id,omitempty"`
	CodeID   string             `bson:"code_id"`
	App      string             `bson:"app"`
	Platform string             `bson:"platform"`
	Version  string             `bson:"version,omitempty"`
	Build    int64              `bson:"build,omitempty"`
	// Session désigne un NAVIGATEUR : le site en tire une au hasard quand le
	// code est saisi, et la garde dans son cookie. Compter les sessions
	// distinctes, c'est compter les testeurs sans rien savoir d'eux.
	Session string    `bson:"session,omitempty"`
	At      time.Time `bson:"at"`
}

// Store est ce que le service demande à la base.
type Store interface {
	InsertCode(ctx context.Context, c *Code) error
	Codes(ctx context.Context) ([]Code, error)
	Revoke(ctx context.Context, id primitive.ObjectID, actor string, at time.Time) (*Code, error)
	CodeExists(ctx context.Context, id primitive.ObjectID) (bool, error)
	InsertDownload(ctx context.Context, d *Download) error
	// Downloads rend les téléchargements depuis `since` (zéro = depuis
	// toujours), du plus récent au plus ancien, au plus `limit`.
	Downloads(ctx context.Context, since time.Time, limit int) ([]Download, error)
}

// ErrDuplicateCode : l'index unique a refusé le code.
var ErrDuplicateCode = errors.New("appaccess: duplicate code")

// ErrCodeNotFound : aucun code ne porte cet identifiant.
var ErrCodeNotFound = errors.New("appaccess: code not found")

// Les refus que la console affiche — chacun avec SON code, pour que sa phrase
// soit traduite au lieu d'être remplacée par « Requête invalide ».
var (
	errCodeTaken = apperr.Conflict("app_code_taken",
		"this access code is already in use, or was used by a revoked group")
	errCodeInvalid = apperr.New("app_code_invalid",
		"an access code is 6 to 40 lowercase letters, digits or dashes",
		http.StatusUnprocessableEntity)
	errCodeNotFound = apperr.NotFound("app_code_not_found", "no access code with this id")
)

// Auditor note qui a changé quoi.
type Auditor interface {
	Record(ctx context.Context, action, resourceType, resourceID string, before, after any)
}

// Service porte les règles du module.
type Service struct {
	store Store
	audit Auditor
	now   func() time.Time
}

func NewService(store Store, audit Auditor) *Service {
	return &Service{store: store, audit: audit, now: func() time.Time { return time.Now().UTC() }}
}

// codeRe : ce qu'un code peut contenir une fois normalisé.
//
// ⚠️ COURT ET SANS SIGNE AMBIGU À L'ÉCRIT : un code se dicte au téléphone et
// se recopie d'une carte. Les majuscules sont refusées à la création, et le
// site met en minuscules ce qu'on saisit — « DIRA-X » et « dira-x » sont le
// même code pour un testeur.
var codeRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{5,39}$`)

// NormalizeCode : espaces retirés, minuscules.
func NormalizeCode(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// generatedAlphabet n'a ni 0/o, ni 1/l/i : un code lu à voix haute ou recopié
// d'un papier ne doit pas hésiter entre deux signes.
const generatedAlphabet = "abcdefghjkmnpqrstuvwxyz23456789"

// GenerateCode tire un code `dira-xxxxxxxx` (8 signes, ~40 bits).
//
// ⚠️ 40 BITS SUFFISENT PARCE QUE LE SITE BORNE LES ESSAIS (8 par quart
// d'heure et par adresse). Le code reste court pour se dicter.
func GenerateCode() (string, error) {
	var b strings.Builder
	b.WriteString("dira-")
	max := big.NewInt(int64(len(generatedAlphabet)))
	for range 8 {
		n, err := rand.Int(rand.Reader, max)
		if err != nil {
			return "", err
		}
		b.WriteByte(generatedAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// CreateRequest : un nouveau code. `code` vide = le serveur en tire un.
type CreateRequest struct {
	Label string `json:"label" validate:"required,max=60"`
	Code  string `json:"code" validate:"max=60"`
	Note  string `json:"note" validate:"max=200"`
}

// Create ouvre un code pour un groupe.
func (s *Service) Create(ctx context.Context, actor string, req CreateRequest) (*Code, error) {
	label := strings.TrimSpace(req.Label)
	if label == "" {
		return nil, apperr.Validation("label is required").
			WithMeta(map[string]any{"fields": []string{"label"}})
	}
	code := NormalizeCode(req.Code)
	generated := code == ""
	if generated {
		var err error
		if code, err = GenerateCode(); err != nil {
			return nil, apperr.Internal(err)
		}
	} else if !codeRe.MatchString(code) {
		return nil, errCodeInvalid.WithMeta(map[string]any{"fields": []string{"code"}})
	}
	c := &Code{
		Label: label, Code: code, Note: strings.TrimSpace(req.Note),
		CreatedAt: s.now(), CreatedBy: actor,
	}
	// Un code tiré au hasard qui tombe sur un code existant : on retire.
	// Saisi à la main, le doublon est une erreur de l'opérateur, et on le dit.
	for attempt := 0; ; attempt++ {
		err := s.store.InsertCode(ctx, c)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrDuplicateCode) {
			return nil, apperr.Internal(err)
		}
		if !generated || attempt >= 3 {
			return nil, errCodeTaken.WithMeta(map[string]any{"fields": []string{"code"}})
		}
		if c.Code, err = GenerateCode(); err != nil {
			return nil, apperr.Internal(err)
		}
	}
	if s.audit != nil {
		// ⚠️ LE CODE N'EST PAS RECOPIÉ AU JOURNAL : le journal se lit plus
		// largement que cette page, et il suffit d'y savoir qui a ouvert
		// quel groupe.
		s.audit.Record(ctx, "app_access.code_created", CollectionCodes, c.ID.Hex(), nil,
			map[string]any{"label": c.Label})
	}
	return c, nil
}

// Revoke ferme un code. Le rejouer ne change rien.
func (s *Service) Revoke(ctx context.Context, actor, id string) (*Code, error) {
	oid, err := primitive.ObjectIDFromHex(id)
	if err != nil {
		return nil, errCodeNotFound
	}
	c, err := s.store.Revoke(ctx, oid, actor, s.now())
	if errors.Is(err, ErrCodeNotFound) {
		return nil, errCodeNotFound
	}
	if err != nil {
		return nil, apperr.Internal(err)
	}
	if s.audit != nil {
		s.audit.Record(ctx, "app_access.code_revoked", CollectionCodes, id, nil,
			map[string]any{"label": c.Label})
	}
	return c, nil
}

// ActiveCode est ce que le site reçoit : de quoi vérifier un code saisi.
type ActiveCode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Code  string `json:"code"`
}

// Active rend les codes qui ouvrent la page.
func (s *Service) Active(ctx context.Context) ([]ActiveCode, error) {
	codes, err := s.store.Codes(ctx)
	if err != nil {
		return nil, apperr.Internal(err)
	}
	out := make([]ActiveCode, 0, len(codes))
	for _, c := range codes {
		if c.Active() {
			out = append(out, ActiveCode{ID: c.ID.Hex(), Label: c.Label, Code: c.Code})
		}
	}
	return out, nil
}

// DownloadRequest : ce que le site déclare après avoir servi un fichier.
type DownloadRequest struct {
	CodeID   string `json:"code_id" validate:"required,len=24,hexadecimal"`
	App      string `json:"app" validate:"required"`
	Platform string `json:"platform" validate:"required,oneof=android ios"`
	Version  string `json:"version" validate:"max=40"`
	Build    int64  `json:"build" validate:"min=0"`
	Session  string `json:"session" validate:"max=64"`
}

var (
	appRe     = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	sessionRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,64}$`)
)

// Record enregistre un téléchargement.
//
// ⚠️ LE CODE PEUT AVOIR ÉTÉ RÉVOQUÉ ENTRE-TEMPS : le site l'a vu actif une
// seconde plus tôt, et le fichier est parti. On compte ce qui a été servi.
// Un identifiant qui ne désigne AUCUN code, en revanche, est refusé : il ne
// viendrait que d'un site mal câblé, et le compter fausserait les chiffres.
func (s *Service) Record(ctx context.Context, req DownloadRequest) error {
	if !appRe.MatchString(req.App) {
		return apperr.Validation("app must be a slug").
			WithMeta(map[string]any{"fields": []string{"app"}})
	}
	if req.Session != "" && !sessionRe.MatchString(req.Session) {
		return apperr.Validation("session must be url-safe").
			WithMeta(map[string]any{"fields": []string{"session"}})
	}
	oid, err := primitive.ObjectIDFromHex(req.CodeID)
	if err != nil {
		return errCodeNotFound
	}
	ok, err := s.store.CodeExists(ctx, oid)
	if err != nil {
		return apperr.Internal(err)
	}
	if !ok {
		return errCodeNotFound
	}
	d := &Download{
		CodeID: req.CodeID, App: req.App, Platform: req.Platform,
		Version: strings.TrimSpace(req.Version), Build: req.Build,
		Session: req.Session, At: s.now(),
	}
	if err := s.store.InsertDownload(ctx, d); err != nil {
		return apperr.Internal(err)
	}
	return nil
}
