package repository

import (
	"errors"
	"time"

	"github.com/zubayermd-dev/ivy/internal/model"
	"github.com/zubayermd-dev/ivy/pkg/logger"
	"gorm.io/gorm"
)

var ErrDuplicate = errors.New("duplicate message")

type SMSRepository struct {
	db *gorm.DB
}

func NewSMSRepository(db *gorm.DB) *SMSRepository {
	return &SMSRepository{db: db}
}

func (r *SMSRepository) Create(sms *model.SMS) error {
	// Deduplication: carrier may re-deliver old messages. Treat a message as a
	// duplicate when the same phone + content + iccid was already stored within
	// the last 48 hours.
	return r.db.Transaction(func(tx *gorm.DB) error {
		var existing model.SMS
		err := tx.Where("phone = ? AND content = ? AND iccid = ?",
			sms.Phone, sms.Content, sms.ICCID).
			Order("created_at DESC").
			First(&existing).Error

		if err == nil {
			diff := sms.Timestamp.Sub(existing.Timestamp)
			if diff < 0 {
				diff = -diff
			}
			if diff < 48*time.Hour {
				logger.Log.Infof("[Dedup] Skipped duplicate SMS from %s", sms.Phone)
				return ErrDuplicate
			}
		} else if !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}

		return tx.Create(sms).Error
	})
}

func (r *SMSRepository) FindByICCID(iccid string) ([]model.SMS, error) {
	var smsList []model.SMS
	err := r.db.Where("iccid = ?", iccid).Order("timestamp desc").Find(&smsList).Error
	return smsList, err
}

// DeleteOlderThan deletes messages received after the given time
// Used to clean up carrier re-deliveries on startup
func (r *SMSRepository) DeleteOlderThan(since time.Time) int64 {
	result := r.db.Where("created_at > ?", since).Delete(&model.SMS{})
	return result.RowsAffected
}
