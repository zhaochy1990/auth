package mysql

import (
	"context"
	"database/sql"
	"errors"
	"time"

	mysqldriver "github.com/go-sql-driver/mysql"
	"github.com/google/uuid"

	"github.com/zhaochy1990/auth-service/internal/apperror"
	"github.com/zhaochy1990/auth-service/internal/repository"
)

func (r *Repository) RegisterUser(ctx context.Context, registration repository.Registration) error {
	return runIdentityTransaction(ctx, r.db, func(tx *sql.Tx) error {
		user := registration.User
		if err := insertUser(ctx, tx, user); err != nil {
			if isDuplicate(err) {
				return apperror.UserAlreadyExists()
			}
			return err
		}
		if registration.SingleUseInvite != "" {
			if err := (&inviteCodeRepo{db: tx}).MarkUsed(ctx, registration.SingleUseInvite, user.ID); err != nil {
				return err
			}
		}
		if err := (&accountRepo{db: tx}).Insert(ctx, registration.Account); err != nil {
			return err
		}
		if registration.RefreshToken != nil {
			if err := (&refreshTokenRepo{db: tx}).Insert(ctx, registration.RefreshToken); err != nil {
				return err
			}
		}
		if link := registration.WeChatLink; link != nil {
			linked, err := insertWeChatLink(ctx, tx, user.ID, link.WeChatAppID, link.OpenID, link.UnionID)
			if err != nil {
				return err
			}
			if !linked {
				return nil
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO auth_registration_outbox
			(event_id, user_id, registered_at, invitation_token, next_attempt_at) VALUES (?, ?, ?, NULLIF(?, ''), ?)`,
			uuid.NewString(), user.ID, user.CreatedAt, registration.InvitationToken, user.CreatedAt)
		return err
	})
}

func runIdentityTransaction(ctx context.Context, db *sql.DB, apply func(*sql.Tx) error) error {
	var err error
	for range 3 {
		err = identityTransaction(ctx, db, apply)
		var mysqlErr *mysqldriver.MySQLError
		if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1213 {
			break
		}
	}
	var appErr *apperror.Error
	if errors.As(err, &appErr) {
		return err
	}
	return dbErr(err)
}

func identityTransaction(ctx context.Context, db *sql.DB, apply func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err := apply(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func insertWeChatLink(ctx context.Context, tx *sql.Tx, userID, appID, openID string, unionID *string) (bool, error) {
	if unionID != nil && *unionID != "" {
		var owner string
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM auth_user_wechat_links
			WHERE unionid = ? AND user_id <> ? LIMIT 1 FOR UPDATE`, *unionID, userID).Scan(&owner)
		if !errors.Is(err, sql.ErrNoRows) {
			return false, err
		}
	} else {
		unionID = nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO auth_user_wechat_links
		(user_id, wechat_app_id, openid, unionid, created_at) VALUES (?, ?, ?, ?, ?)`,
		userID, appID, openID, nullString(unionID), time.Now().UTC())
	if isDuplicate(err) {
		return false, nil
	}
	return err == nil, err
}

func (r *Repository) PendingRegistrationReceipts(ctx context.Context, now time.Time, limit int) ([]repository.PendingRegistrationReceipt, error) {
	rows, err := r.db.QueryContext(ctx, `SELECT event_id, user_id, registered_at, COALESCE(invitation_token, ''), attempts
		FROM auth_registration_outbox WHERE next_attempt_at <= ? ORDER BY next_attempt_at, event_id LIMIT ?`, now, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pending []repository.PendingRegistrationReceipt
	for rows.Next() {
		var receipt repository.PendingRegistrationReceipt
		if err := rows.Scan(&receipt.EventID, &receipt.UserID, &receipt.RegisteredAt, &receipt.InvitationToken, &receipt.Attempts); err != nil {
			return nil, err
		}
		pending = append(pending, receipt)
	}
	return pending, rows.Err()
}

func (r *Repository) AcknowledgeRegistrationReceipt(ctx context.Context, eventID string) error {
	_, err := r.db.ExecContext(ctx, `DELETE FROM auth_registration_outbox WHERE event_id = ?`, eventID)
	return err
}

func (r *Repository) RetryRegistrationReceipt(ctx context.Context, eventID string, attempts int, next time.Time) error {
	_, err := r.db.ExecContext(ctx, `UPDATE auth_registration_outbox SET attempts = attempts + 1, next_attempt_at = ?
		WHERE event_id = ? AND attempts = ?`, next, eventID, attempts)
	return err
}
