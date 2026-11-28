package appaccess

import (
	"context"
	"errors"
	"time"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"

	"github.com/kgtech-org/dira-core-api/pkg/db"
)

// Repository est le Store sur MongoDB.
type Repository struct {
	codes     *mongo.Collection
	downloads *mongo.Collection
}

func NewRepository(m *db.Mongo) *Repository {
	return &Repository{
		codes:     m.DB.Collection(CollectionCodes),
		downloads: m.DB.Collection(CollectionDownloads),
	}
}

func (r *Repository) InsertCode(ctx context.Context, c *Code) error {
	c.ID = primitive.NewObjectID()
	_, err := r.codes.InsertOne(ctx, c)
	if mongo.IsDuplicateKeyError(err) {
		return ErrDuplicateCode
	}
	return err
}

// Codes rend TOUS les codes, révoqués compris, les plus récents d'abord. Ils
// se comptent en dizaines : aucune pagination.
func (r *Repository) Codes(ctx context.Context) ([]Code, error) {
	cur, err := r.codes.Find(ctx, bson.M{}, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}))
	if err != nil {
		return nil, err
	}
	out := []Code{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// Revoke pose la date de révocation SI elle manque, puis rend le code tel
// qu'il est : rejouer la révocation ne déplace pas sa date.
func (r *Repository) Revoke(ctx context.Context, id primitive.ObjectID, actor string, at time.Time) (*Code, error) {
	if _, err := r.codes.UpdateOne(ctx,
		bson.M{"_id": id, "revoked_at": bson.M{"$exists": false}},
		bson.M{"$set": bson.M{"revoked_at": at, "revoked_by": actor}}); err != nil {
		return nil, err
	}
	var c Code
	err := r.codes.FindOne(ctx, bson.M{"_id": id}).Decode(&c)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrCodeNotFound
	}
	if err != nil {
		return nil, err
	}
	return &c, nil
}

func (r *Repository) CodeExists(ctx context.Context, id primitive.ObjectID) (bool, error) {
	n, err := r.codes.CountDocuments(ctx, bson.M{"_id": id}, options.Count().SetLimit(1))
	return n > 0, err
}

func (r *Repository) InsertDownload(ctx context.Context, d *Download) error {
	d.ID = primitive.NewObjectID()
	_, err := r.downloads.InsertOne(ctx, d)
	return err
}

func (r *Repository) Downloads(ctx context.Context, since time.Time, limit int) ([]Download, error) {
	filter := bson.M{}
	if !since.IsZero() {
		filter["at"] = bson.M{"$gte": since}
	}
	cur, err := r.downloads.Find(ctx, filter, options.Find().
		SetSort(bson.D{{Key: "at", Value: -1}}).
		SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	out := []Download{}
	if err := cur.All(ctx, &out); err != nil {
		return nil, err
	}
	return out, nil
}
