package repository

import (
	"time"

	"github.com/zubayermd-dev/ivy/internal/model"
	"gorm.io/gorm"
)

type CallRepository struct {
	db *gorm.DB
}

func NewCallRepository(db *gorm.DB) *CallRepository {
	return &CallRepository{db: db}
}

// CreateLive inserts a call record without deduplication (used for real-time URCs).
func (r *CallRepository) CreateLive(rec *model.CallRecord) error {
	return r.db.Create(rec).Error
}

// UpdatePhone updates the phone number of a call record.
func (r *CallRepository) UpdatePhone(id uint, phone string) error {
	return r.db.Model(&model.CallRecord{}).Where("id = ?", id).Update("phone_number", phone).Error
}

// UpdateDirection updates the direction of a call record.
func (r *CallRepository) UpdateDirection(id uint, direction string) error {
	return r.db.Model(&model.CallRecord{}).Where("id = ?", id).Update("direction", direction).Error
}

// UpdateDuration updates the duration of a call record.
func (r *CallRepository) UpdateDuration(id uint, duration int) error {
	return r.db.Model(&model.CallRecord{}).Where("id = ?", id).Update("duration", duration).Error
}

// Create inserts a call record, skipping duplicates that match
// phone + direction + timestamp within 5 seconds.
func (r *CallRepository) Create(rec *model.CallRecord) error {
	var existing model.CallRecord
	err := r.db.Where("phone_number = ? AND direction = ? AND iccid = ?",
		rec.PhoneNumber, rec.Direction, rec.ICCID).
		Order("timestamp desc").
		First(&existing).Error
	if err == nil {
		diff := rec.Timestamp.Sub(existing.Timestamp)
		if diff < 0 {
			diff = -diff
		}
		if diff < 5*time.Minute {
			return nil // duplicate
		}
	} else if err != gorm.ErrRecordNotFound {
		return err
	}
	return r.db.Create(rec).Error
}

func (r *CallRepository) List(iccid, direction string, page, limit int) ([]model.CallRecord, int64, error) {
	q := r.db.Model(&model.CallRecord{})
	if iccid != "" {
		q = q.Where("iccid = ?", iccid)
	}
	if direction != "" && direction != "all" {
		q = q.Where("direction = ?", direction)
	}
	var total int64
	if err := q.Count(&total).Error; err != nil {
		return nil, 0, err
	}
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	var list []model.CallRecord
	err := q.Order("timestamp desc").Limit(limit).Offset((page - 1) * limit).Find(&list).Error
	return list, total, err
}

func (r *CallRepository) DeleteOlderThan(since time.Time) int64 {
	res := r.db.Where("created_at < ?", since).Delete(&model.CallRecord{})
	return res.RowsAffected
}