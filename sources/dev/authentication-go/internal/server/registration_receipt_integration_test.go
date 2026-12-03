package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/zhaochy1990/auth-service/internal/domain"
	"github.com/zhaochy1990/auth-service/internal/registrationdelivery"
	"github.com/zhaochy1990/auth-service/internal/repository"
	"github.com/zhaochy1990/auth-service/internal/server"
)

const registrationInternalToken = "test-registration-internal-token"

func TestRegistrationReceiptsDeliveredAfterRetry(t *testing.T) {
	ta := newTestApp(t)
	emailBody := map[string]string{"email": "new-runner@example.test", "password": "Password1!"}
	email := ta.do(http.MethodPost, "/api/auth/register", emailBody, ta.clientHeaders())
	mustStatus(t, email, http.StatusCreated)
	mustStatus(t, ta.do(http.MethodPost, "/api/auth/register", emailBody, ta.clientHeaders()), http.StatusConflict)
	mustStatus(t, ta.do(http.MethodPost, "/api/auth/login", emailBody, ta.clientHeaders()), http.StatusOK)

	phone := smsPhone(182)
	mustStatus(t, smsSend(t, ta, phone), http.StatusOK)
	sms := ta.do(http.MethodPost, "/api/auth/sms/verify", map[string]string{
		"phone": phone, "code": "123456", "invitation_token": "sms-invitation",
	}, ta.clientHeaders())
	mustStatus(t, sms, http.StatusOK)
	seedCode(t, ta, repository.SmsSceneLogin, phone, "123456")
	_ = smsVerify(t, ta, phone, "123456", nil)

	wechatPhone := "13800000183"
	mustStatus(t, smsSendScene(t, ta, wechatPhone, repository.SmsSceneBindPhone), http.StatusOK)
	wechat := ta.phoneBindGrant(t, "code-bindable", url.Values{
		"phone": {wechatPhone}, "code": {"123456"}, "invitation_token": {"wechat-invitation"},
	})
	mustStatus(t, wechat, http.StatusOK)
	var wechatTokens phoneBindTokenResp
	decode(t, wechat, &wechatTokens)
	if !wechatTokens.Registered {
		t.Fatal("first WeChat registration did not report account creation")
	}
	seedCode(t, ta, repository.SmsSceneBindPhone, wechatPhone, "123456")
	mustStatus(t, ta.phoneBindGrant(t, "code-bindable", url.Values{"phone": {wechatPhone}, "code": {"123456"}}), http.StatusOK)
	seedCode(t, ta, repository.SmsSceneBindPhone, phone, "123456")
	mustStatus(t, ta.phoneBindGrant(t, "code-bound", url.Values{"phone": {phone}, "code": {"123456"}}), http.StatusOK)
	conflictPhone := "13800000184"
	seedCode(t, ta, repository.SmsSceneBindPhone, conflictPhone, "123456")
	mustStatus(t, ta.phoneBindGrant(t, "code-bindable", url.Values{"phone": {conflictPhone}, "code": {"123456"}}), http.StatusOK)

	var emailTokens, smsTokens smsTokenResponse
	decode(t, email, &emailTokens)
	decode(t, sms, &smsTokens)
	accounts := map[string]string{
		registrationSubject(t, ta, emailTokens.AccessToken):  "",
		registrationSubject(t, ta, smsTokens.AccessToken):    "sms-invitation",
		registrationSubject(t, ta, wechatTokens.AccessToken): "wechat-invitation",
	}
	if len(accounts) != 3 {
		t.Fatalf("expected three different accounts, got %d", len(accounts))
	}
	pending, err := ta.repo.PendingRegistrationReceipts(t.Context(), time.Now().Add(time.Hour).UTC(), 10)
	if err != nil || len(pending) != len(accounts) {
		t.Fatalf("outbox after registration and login: %d receipts, %v", len(pending), err)
	}
	expectedReceipts := make(map[string]repository.RegistrationReceipt)
	for _, receipt := range pending {
		invitation, ok := accounts[receipt.UserID]
		user, err := ta.repo.Users().FindByID(t.Context(), receipt.UserID)
		if err != nil || user == nil || !ok || receipt.InvitationToken != invitation || !receipt.RegisteredAt.Equal(user.CreatedAt) {
			t.Fatalf("registration facts do not match account %s: %v", receipt.UserID, err)
		}
		expectedReceipts[receipt.EventID] = receipt.RegistrationReceipt
	}

	var mu sync.Mutex
	attempts := make(map[string]int)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/internal/registration-receipts" || r.Header.Get("X-Internal-Token") != registrationInternalToken {
			t.Error("Auth did not make an authenticated receipt request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var receipt repository.RegistrationReceipt
		if err := json.NewDecoder(r.Body).Decode(&receipt); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		expected, ok := expectedReceipts[receipt.EventID]
		if !ok || receipt.UserID != expected.UserID || receipt.InvitationToken != expected.InvitationToken || !receipt.RegisteredAt.Equal(expected.RegisteredAt) {
			t.Errorf("delivery changed registration facts for event %s", receipt.EventID)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		mu.Lock()
		attempts[receipt.EventID]++
		attempt := attempts[receipt.EventID]
		mu.Unlock()
		if attempt == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if attempt == 2 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer receiver.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		registrationdelivery.Run(ctx, ta.repo, receiver.URL, registrationInternalToken)
	}()
	defer func() {
		cancel()
		<-stopped
	}()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		remaining, err := ta.repo.PendingRegistrationReceipts(ctx, time.Now().Add(time.Hour).UTC(), 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(remaining) == 0 {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("outbox did not drain: %d receipts remaining", len(remaining))
		case <-ticker.C:
		}
	}
	mu.Lock()
	for _, receipt := range pending {
		if attempts[receipt.EventID] != 3 {
			t.Errorf("stable event %s delivered %d times, want 3", receipt.EventID, attempts[receipt.EventID])
		}
	}
	mu.Unlock()
}

func registrationSubject(t *testing.T, ta *testApp, token string) string {
	t.Helper()
	me := ta.do(http.MethodGet, "/api/users/me", nil, ta.bearer(token))
	mustStatus(t, me, http.StatusOK)
	var profile struct{ ID string }
	decode(t, me, &profile)
	if _, err := uuid.Parse(profile.ID); err != nil {
		t.Fatalf("invalid account ID: %q", profile.ID)
	}
	return profile.ID
}

type phoneRegistrationBarrier struct {
	repository.UserRepository
	phone string
	reads atomic.Int32
	ready chan struct{}
}

func (r *phoneRegistrationBarrier) FindByPhone(ctx context.Context, phone string) (*domain.User, error) {
	user, err := r.UserRepository.FindByPhone(ctx, phone)
	if phone == r.phone {
		switch r.reads.Add(1) {
		case 1:
			select {
			case <-r.ready:
			case <-time.After(5 * time.Second):
				return nil, context.DeadlineExceeded
			}
		case 2:
			close(r.ready)
		}
	}
	return user, err
}

type registrationRaceRepository struct {
	repository.Repository
	users repository.UserRepository
}

func (r registrationRaceRepository) Users() repository.UserRepository { return r.users }

func TestConcurrentPhoneRegistrationEnqueuesOnlyTheCreator(t *testing.T) {
	ta := newTestApp(t)
	phone := smsPhone(185)
	users := &phoneRegistrationBarrier{UserRepository: ta.repo.Users(), phone: phone, ready: make(chan struct{})}
	ta.engine = server.NewRouter(registrationRaceRepository{Repository: ta.repo, users: users}, ta.jwt, ta.cfg, ta.smsStore, nil, nil)
	seedCode(t, ta, repository.SmsSceneLogin, phone, "123456")
	seedCode(t, ta, repository.SmsSceneBindPhone, phone, "123456")

	var sms, wechat *httptest.ResponseRecorder
	var requests sync.WaitGroup
	requests.Go(func() {
		sms = ta.do(http.MethodPost, "/api/auth/sms/verify", map[string]string{
			"phone": phone, "code": "123456", "invitation_token": "sms",
		}, ta.clientHeaders())
	})
	requests.Go(func() {
		wechat = ta.phoneBindGrant(t, "code-bindable", url.Values{
			"phone": {phone}, "code": {"123456"}, "invitation_token": {"wechat"},
		})
	})
	requests.Wait()
	mustStatus(t, sms, http.StatusOK)
	mustStatus(t, wechat, http.StatusOK)
	var smsTokens smsTokenResponse
	var wechatTokens phoneBindTokenResp
	decode(t, sms, &smsTokens)
	decode(t, wechat, &wechatTokens)
	subject := registrationSubject(t, ta, smsTokens.AccessToken)
	if got := registrationSubject(t, ta, wechatTokens.AccessToken); got != subject {
		t.Fatalf("concurrent paths got different accounts: %s and %s", subject, got)
	}
	winner := "sms"
	if wechatTokens.Registered {
		winner = "wechat"
	}
	pending, err := ta.repo.PendingRegistrationReceipts(t.Context(), time.Now().Add(time.Minute).UTC(), 10)
	if err != nil || len(pending) != 1 || pending[0].UserID != subject || pending[0].InvitationToken != winner {
		t.Fatalf("expected one receipt for %s registration, got %v (%v)", winner, pending, err)
	}
}
