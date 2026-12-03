package registrationdelivery

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/zhaochy1990/auth-service/internal/repository"
	"github.com/zhaochy1990/x/logger"
)

const receiptPath = "/api/internal/registration-receipts"

type Outbox interface {
	PendingRegistrationReceipts(ctx context.Context, now time.Time, limit int) ([]repository.PendingRegistrationReceipt, error)
	AcknowledgeRegistrationReceipt(ctx context.Context, eventID string) error
	RetryRegistrationReceipt(ctx context.Context, eventID string, attempts int, next time.Time) error
}

func Run(ctx context.Context, outbox Outbox, baseURL, internalToken string) {
	client := &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	endpoint := strings.TrimRight(baseURL, "/") + receiptPath
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		deliverPending(ctx, outbox, client, endpoint, internalToken)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func deliverPending(ctx context.Context, outbox Outbox, client *http.Client, endpoint, token string) {
	receipts, err := outbox.PendingRegistrationReceipts(ctx, time.Now().UTC(), 25)
	if err != nil {
		if ctx.Err() == nil {
			logger.S().Errorw("read registration outbox", "error", err)
		}
		return
	}
	for _, pending := range receipts {
		err := send(ctx, client, endpoint, token, pending.RegistrationReceipt)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			logger.S().Warnw("registration receipt delivery failed", "event_id", pending.EventID, "error", err)
			delay := time.Duration(min(60, 1<<min(pending.Attempts, 6))) * time.Second
			err = outbox.RetryRegistrationReceipt(ctx, pending.EventID, pending.Attempts, time.Now().UTC().Add(delay))
		} else {
			err = outbox.AcknowledgeRegistrationReceipt(ctx, pending.EventID)
		}
		if err != nil && ctx.Err() == nil {
			logger.S().Errorw("update registration outbox", "event_id", pending.EventID, "error", err)
		}
	}
}

func send(ctx context.Context, client *http.Client, endpoint, token string, receipt repository.RegistrationReceipt) error {
	payload, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("running returned status %d", resp.StatusCode)
	}
	return nil
}
