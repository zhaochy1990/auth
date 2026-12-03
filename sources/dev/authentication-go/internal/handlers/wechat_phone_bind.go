package handlers

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/zhaochy1990/auth-service/internal/apperror"
	"github.com/zhaochy1990/auth-service/internal/domain"
	"github.com/zhaochy1990/auth-service/internal/middleware"
	"github.com/zhaochy1990/auth-service/internal/repository"
	"github.com/zhaochy1990/auth-service/internal/wechat"
)

// grantWeChatPhoneBind is the wechat_phone_bind grant: a WeChat identity with
// no account (needs_binding) is bound to the account a phone number identifies
// — registering a 手机号账号 when nobody holds that number yet (ADR 0011). The
// verification code is the authorisation: it proves ownership of the number,
// so the number's account is the binding target. This is not account merging —
// nothing moves between accounts.
const grantWeChatPhoneBind = "wechat_phone_bind"

func (h *Handler) handleWeChatPhoneBind(c *gin.Context, req *tokenRequest) {
	ctx := c.Request.Context()

	// The phone+code proof and the email+password proof are two different bind
	// flows on two different grants; a request carrying both is malformed.
	if req.Email != nil || (req.Password != nil && *req.Password != "") {
		middleware.RespondError(c, apperror.BadRequest("The wechat_phone_bind grant does not accept 'email' or 'password'"))
		return
	}
	if req.Phone == nil || *req.Phone == "" {
		middleware.RespondError(c, apperror.BadRequest("Missing 'phone' parameter"))
		return
	}
	if req.Code == nil || *req.Code == "" {
		middleware.RespondError(c, apperror.BadRequest("Missing 'code' parameter"))
		return
	}
	phone, err := domain.ParsePhoneNumber(*req.Phone)
	if err != nil {
		middleware.RespondError(c, apperror.BadRequest("Invalid phone number"))
		return
	}

	app, wechatAppID, session, err := h.resolveWeChatSession(c, req)
	if err != nil {
		middleware.RespondError(c, err)
		return
	}

	user, err := h.Repo.Users().FindByPhone(ctx, phone.String())
	if err != nil {
		middleware.RespondError(c, err)
		return
	}

	if user != nil && !user.IsActive {
		middleware.RespondError(c, apperror.UserDisabled())
		return
	}

	// For a brand-new phone the invite gate is checked BEFORE the code is
	// consumed (ADR 0006), exactly like the SMS login-or-register flow.
	if user == nil {
		if _, err := h.resolveInviteGate(ctx, nil); err != nil {
			middleware.RespondError(c, err)
			return
		}
	}

	result, err := h.SMSStore.VerifyCode(ctx, repository.SmsSceneBindPhone, phone.String(), *req.Code, smsMaxAttempts)
	if err != nil {
		middleware.RespondError(c, err)
		return
	}
	switch result {
	case repository.SmsVerifyInvalid:
		middleware.RespondError(c, apperror.SmsCodeInvalid())
		return
	case repository.SmsVerifyExpired:
		middleware.RespondError(c, apperror.SmsCodeExpired())
		return
	case repository.SmsVerifyAttemptsExceeded:
		middleware.RespondError(c, apperror.SmsAttemptsExceeded())
		return
	}

	registered := false
	if user == nil {
		link := &domain.WeChatLink{WeChatAppID: wechatAppID, OpenID: session.OpenID, UnionID: session.UnionID}
		user, registered, err = h.registerPhoneUser(ctx, phone.String(), nil, link, req.InvitationToken)
		if err != nil {
			middleware.RespondError(c, err)
			return
		}
	}
	if !user.IsActive {
		middleware.RespondError(c, apperror.UserDisabled())
		return
	}

	if !registered {
		if err := h.bindWeChatIdentityIfFree(ctx, user, wechatAppID, session); err != nil {
			middleware.RespondError(c, err)
			return
		}
	}

	h.respondTokenExchange(c, req, user, app, registered)
}

// weChatIdentityHeld reports whether the exchanged identity (openid within
// this mini-program, or the cross-mini-program unionid) already belongs to a
// different account than target. target may be nil (brand-new phone); an
// identity bound to the target itself is not held — the bind then degrades to
// an idempotent no-op.
func (h *Handler) weChatIdentityHeld(ctx context.Context, wechatAppID string, session *wechat.SessionResult, target *domain.User) (bool, error) {
	existing, err := h.Repo.Users().FindByWeChatOpenID(ctx, wechatAppID, session.OpenID)
	if err != nil {
		return false, err
	}
	if existing != nil && (target == nil || existing.ID != target.ID) {
		return true, nil
	}
	if session.UnionID != nil && *session.UnionID != "" {
		existing, err = h.Repo.Users().FindByWeChatUnionID(ctx, *session.UnionID)
		if err != nil {
			return false, err
		}
		if existing != nil && (target == nil || existing.ID != target.ID) {
			return true, nil
		}
	}
	return false, nil
}
