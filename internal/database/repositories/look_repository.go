package repositories

import (
	"context"
	"errors"
	"fmt"

	"github.com/bbernstein/lacylights-go/internal/database/models"
	"github.com/lucsky/cuid"
	"gorm.io/gorm"
)

// ErrLookInUse is matched (via errors.Is) by every *LookInUseError.
var ErrLookInUse = errors.New("look is in use")

// LookInUseError reports that a look cannot be deleted because cues or look
// board buttons (in any project) still reference it.
type LookInUseError struct {
	CueCount    int64
	ButtonCount int64
}

// Error returns the user-facing message naming both reference counts.
func (e *LookInUseError) Error() string {
	return fmt.Sprintf("Look is used by %d cue(s) and %d look board button(s)", e.CueCount, e.ButtonCount)
}

// Is reports whether target is ErrLookInUse.
func (e *LookInUseError) Is(target error) bool { return target == ErrLookInUse }

// LookRepository handles look data access.
type LookRepository struct {
	db *gorm.DB
}

// NewLookRepository creates a new LookRepository.
func NewLookRepository(db *gorm.DB) *LookRepository {
	return &LookRepository{db: db}
}

// FindByProjectID returns all looks in a project.
func (r *LookRepository) FindByProjectID(ctx context.Context, projectID string) ([]models.Look, error) {
	var looks []models.Look
	result := r.db.WithContext(ctx).
		Where("project_id = ?", projectID).
		Order("created_at DESC").
		Find(&looks)
	return looks, result.Error
}

// FindNamesByProjectID returns only the names of a project's looks.
func (r *LookRepository) FindNamesByProjectID(ctx context.Context, projectID string) ([]string, error) {
	var names []string
	result := r.db.WithContext(ctx).
		Model(&models.Look{}).
		Where("project_id = ?", projectID).
		Pluck("name", &names)
	return names, result.Error
}

// FindByID returns a look by ID.
func (r *LookRepository) FindByID(ctx context.Context, id string) (*models.Look, error) {
	var look models.Look
	result := r.db.WithContext(ctx).First(&look, "id = ?", id)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &look, nil
}

// FindByIDs batches FindByID into a single SELECT … WHERE id IN (…). Returns
// rows in arbitrary order; callers index by ID. Empty input returns an empty
// slice without issuing a query.
func (r *LookRepository) FindByIDs(ctx context.Context, ids []string) ([]models.Look, error) {
	if len(ids) == 0 {
		return []models.Look{}, nil
	}
	var looks []models.Look
	for _, chunk := range chunkIDs(ids) {
		var part []models.Look
		if err := r.db.WithContext(ctx).Where("id IN ?", chunk).Find(&part).Error; err != nil {
			return nil, err
		}
		looks = append(looks, part...)
	}
	return looks, nil
}

// Create creates a new look.
func (r *LookRepository) Create(ctx context.Context, look *models.Look) error {
	if look.ID == "" {
		look.ID = cuid.New()
	}
	if look.RefID == "" {
		look.RefID = look.ID
	}
	return r.db.WithContext(ctx).Create(look).Error
}

// Update updates an existing look.
func (r *LookRepository) Update(ctx context.Context, look *models.Look) error {
	return r.db.WithContext(ctx).Save(look).Error
}

// Delete deletes a look and its fixture values in one transaction. If any cue
// or look board button (in any project) still references the look, nothing is
// deleted and a *LookInUseError (matching ErrLookInUse) is returned.
func (r *LookRepository) Delete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var cueCount, buttonCount int64
		if err := tx.Model(&models.Cue{}).Where("look_id = ?", id).Count(&cueCount).Error; err != nil {
			return err
		}
		if err := tx.Model(&models.LookBoardButton{}).Where("look_id = ?", id).Count(&buttonCount).Error; err != nil {
			return err
		}
		if cueCount > 0 || buttonCount > 0 {
			return &LookInUseError{CueCount: cueCount, ButtonCount: buttonCount}
		}
		if err := tx.Where("look_id = ?", id).Delete(&models.FixtureValue{}).Error; err != nil {
			return err
		}
		return tx.Delete(&models.Look{}, "id = ?", id).Error
	})
}

// GetFixtureValues returns all fixture values for a look.
func (r *LookRepository) GetFixtureValues(ctx context.Context, lookID string) ([]models.FixtureValue, error) {
	var values []models.FixtureValue
	result := r.db.WithContext(ctx).
		Where("look_id = ?", lookID).
		Order("look_order ASC").
		Find(&values)
	return values, result.Error
}

// CountFixtures returns the number of fixtures in a look.
func (r *LookRepository) CountFixtures(ctx context.Context, lookID string) (int64, error) {
	var count int64
	result := r.db.WithContext(ctx).
		Model(&models.FixtureValue{}).
		Where("look_id = ?", lookID).
		Count(&count)
	return count, result.Error
}

// CreateWithFixtureValues creates a look with its fixture values in a transaction.
func (r *LookRepository) CreateWithFixtureValues(ctx context.Context, look *models.Look, fixtureValues []models.FixtureValue) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if look.ID == "" {
			look.ID = cuid.New()
		}
		if look.RefID == "" {
			look.RefID = look.ID
		}
		if err := tx.Create(look).Error; err != nil {
			return err
		}

		if len(fixtureValues) > 0 {
			for i := range fixtureValues {
				if fixtureValues[i].ID == "" {
					fixtureValues[i].ID = cuid.New()
				}
				fixtureValues[i].LookID = look.ID
			}
			if err := tx.Create(&fixtureValues).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteFixtureValues deletes all fixture values for a look.
func (r *LookRepository) DeleteFixtureValues(ctx context.Context, lookID string) error {
	return r.db.WithContext(ctx).Delete(&models.FixtureValue{}, "look_id = ?", lookID).Error
}

// CreateFixtureValue creates a fixture value.
func (r *LookRepository) CreateFixtureValue(ctx context.Context, value *models.FixtureValue) error {
	if value.ID == "" {
		value.ID = cuid.New()
	}
	return r.db.WithContext(ctx).Create(value).Error
}

// CreateFixtureValues creates multiple fixture values.
func (r *LookRepository) CreateFixtureValues(ctx context.Context, values []models.FixtureValue) error {
	if len(values) == 0 {
		return nil
	}
	for i := range values {
		if values[i].ID == "" {
			values[i].ID = cuid.New()
		}
	}
	return r.db.WithContext(ctx).Create(&values).Error
}

// DeleteFixtureValue deletes a single fixture value by fixture ID and look ID.
func (r *LookRepository) DeleteFixtureValue(ctx context.Context, lookID, fixtureID string) error {
	return r.db.WithContext(ctx).Delete(&models.FixtureValue{}, "look_id = ? AND fixture_id = ?", lookID, fixtureID).Error
}

// DeleteFixtureValuesByFixtureID deletes all fixture values referencing a specific fixture (across all looks).
// This should be called when a fixture is deleted to clean up orphaned references.
func (r *LookRepository) DeleteFixtureValuesByFixtureID(ctx context.Context, fixtureID string) error {
	return r.db.WithContext(ctx).Delete(&models.FixtureValue{}, "fixture_id = ?", fixtureID).Error
}

// UpdateAndReplaceFixtureValues atomically renames a Look and replaces its
// FixtureValues in a single transaction. If CreateFixtureValues fails after
// DeleteFixtureValues, the entire change is rolled back so the Look retains
// its previous values rather than being left empty.
//
// Only the Name field is updated — RefID is intentionally protected from
// overwrite (it's frozen post-creation per Task 14c contract).
func (r *LookRepository) UpdateAndReplaceFixtureValues(ctx context.Context, look *models.Look, values []models.FixtureValue) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&models.Look{}).
			Where("id = ?", look.ID).
			Updates(map[string]interface{}{"name": look.Name}).Error; err != nil {
			return err
		}
		if err := tx.Delete(&models.FixtureValue{}, "look_id = ?", look.ID).Error; err != nil {
			return err
		}
		if len(values) == 0 {
			return nil
		}
		for i := range values {
			if values[i].ID == "" {
				values[i].ID = cuid.New()
			}
			values[i].LookID = look.ID
		}
		return tx.Create(&values).Error
	})
}

// ReplaceFixtureValues replaces all of a look's fixture values in one
// transaction. When look is non-nil, it is saved first (a full-row Save, like
// Update) in the same transaction. Then every fixture_values row of lookID is
// deleted and values are inserted one by one, each with LookID set to lookID
// and a new ID when it has none.
//
// If any step fails, for example an insert that the fixture_values.fixture_id
// foreign key rejects because the fixture does not exist, the whole change
// rolls back: the look keeps its previous row and fixture values, and the
// error is returned. With foreign keys enforced, a delete followed by inserts
// outside a transaction would leave the look empty or partial instead.
func (r *LookRepository) ReplaceFixtureValues(ctx context.Context, lookID string, look *models.Look, values []models.FixtureValue) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if look != nil {
			if err := tx.Save(look).Error; err != nil {
				return err
			}
		}
		if err := tx.Delete(&models.FixtureValue{}, "look_id = ?", lookID).Error; err != nil {
			return err
		}
		for i := range values {
			if values[i].ID == "" {
				values[i].ID = cuid.New()
			}
			values[i].LookID = lookID
			if err := tx.Create(&values[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// GetFixtureValue returns a specific fixture value by look and fixture ID.
func (r *LookRepository) GetFixtureValue(ctx context.Context, lookID, fixtureID string) (*models.FixtureValue, error) {
	var value models.FixtureValue
	result := r.db.WithContext(ctx).Where("look_id = ? AND fixture_id = ?", lookID, fixtureID).First(&value)
	if result.Error != nil {
		if result.Error == gorm.ErrRecordNotFound {
			return nil, nil
		}
		return nil, result.Error
	}
	return &value, nil
}

// UpdateFixtureValue updates a fixture value.
func (r *LookRepository) UpdateFixtureValue(ctx context.Context, value *models.FixtureValue) error {
	return r.db.WithContext(ctx).Save(value).Error
}

// MergeFixtureValues merges fixture values into a look in one transaction.
// When look is non-nil, it is saved first (a full-row Save, like Update) in
// the same transaction. Then each of updates is saved (a full-row Save, like
// UpdateFixtureValue), in order, and each of inserts is created, in order,
// with LookID set to lookID and a new ID when it has none. Nothing is
// deleted.
//
// If any step fails, for example an insert that the fixture_values.fixture_id
// foreign key rejects because the fixture does not exist, the whole change
// rolls back: the look keeps its previous row and fixture values, and the
// error is returned. Outside a transaction, the look row and the values
// written before the failing one would stay changed instead.
func (r *LookRepository) MergeFixtureValues(ctx context.Context, lookID string, look *models.Look, updates, inserts []models.FixtureValue) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if look != nil {
			if err := tx.Save(look).Error; err != nil {
				return err
			}
		}
		for i := range updates {
			if err := tx.Save(&updates[i]).Error; err != nil {
				return err
			}
		}
		for i := range inserts {
			if inserts[i].ID == "" {
				inserts[i].ID = cuid.New()
			}
			inserts[i].LookID = lookID
			if err := tx.Create(&inserts[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// MapByRefID resolves a batch of (projectID, refID) pairs in one query.
// Returns a map keyed by refID; unresolved refIDs are absent from the map.
func (r *LookRepository) MapByRefID(ctx context.Context, projectID string, refIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(refIDs))
	if len(refIDs) == 0 {
		return out, nil
	}
	type row struct {
		ID    string
		RefID string
	}
	var rows []row
	err := r.db.WithContext(ctx).
		Model(&models.Look{}).
		Select("id, ref_id").
		Where("project_id = ? AND ref_id IN ?", projectID, refIDs).
		Find(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r.RefID] = r.ID
	}
	return out, nil
}

// FindByRefID resolves a single (projectID, refID). (nil, nil) on miss.
func (r *LookRepository) FindByRefID(ctx context.Context, projectID, refID string) (*models.Look, error) {
	var look models.Look
	result := r.db.WithContext(ctx).
		Where("project_id = ? AND ref_id = ?", projectID, refID).
		First(&look)
	if result.Error != nil {
		if errors.Is(result.Error, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, result.Error
	}
	return &look, nil
}
