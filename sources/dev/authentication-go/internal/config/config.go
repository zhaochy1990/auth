// Package config loads service configuration from a YAML file, overridable by
// environment variables, using the viper wrapper in
// github.com/zhaochy1990/x/viper (no hand-rolled env loader).
package config

import (
	"fmt"
	"os"
	"strings"

	xviper "github.com/zhaochy1990/x/viper"
)

// Config holds all runtime configuration. Every field carries a mapstructure
// tag whose value is both the YAML key and, uppercased, the environment
// variable that overrides it (viper's env-key replacer maps "-" and "." to
// "_", so e.g. `mysql_dsn` <- MYSQL_DSN).
//
// Env overrides only apply to keys that exist in the YAML file — viper checks
// the environment per config key, it does not discover env-only vars. Keep the
// shipped config.yml (baked into the image) as the complete key list, or a
// deployment's custom file must spell out every key it wants to override.
type Config struct {
	// MySQL is the only storage backend; MySQLDSN is required. Accepts URL
	// style (mysql://user:pass@host:3306/db) and Go driver style DSNs.
	MySQLDSN       string `mapstructure:"mysql_dsn" validate:"required"`
	MySQLTLSCAPEM  string `mapstructure:"mysql_tls_ca_pem"`
	MySQLTLSCAPath string `mapstructure:"mysql_tls_ca_path"`

	JWTPrivateKeyPath         string `mapstructure:"jwt_private_key_path"`
	JWTPublicKeyPath          string `mapstructure:"jwt_public_key_path"`
	JWTIssuer                 string `mapstructure:"jwt_issuer"`
	JWTAccessTokenExpirySecs  int64  `mapstructure:"jwt_access_token_expiry_secs"`
	JWTRefreshTokenExpiryDays int64  `mapstructure:"jwt_refresh_token_expiry_days"`

	ServerHost         string `mapstructure:"server_host"`
	ServerPort         int    `mapstructure:"server_port"`
	CORSAllowedOrigins string `mapstructure:"cors_allowed_origins"`

	// EnableTestProviders gates the "test" auth provider. Off in production.
	EnableTestProviders bool `mapstructure:"auth_enable_test_providers"`
	// SwaggerEnabled gates the /swagger UI + spec. Off in production. The UI is
	// only served when the binary is also built with `-tags swagger`.
	SwaggerEnabled bool `mapstructure:"swagger_enabled"`
	// WeChatCode2SessionURL overrides the WeChat code2Session endpoint (tests).
	WeChatCode2SessionURL string `mapstructure:"wechat_code2session_url"`
	// WeChatStableTokenURL / WeChatWxACodeURL override the stable_token and
	// getwxacodeunlimit endpoints (tests only), like WeChatCode2SessionURL.
	WeChatStableTokenURL string `mapstructure:"wechat_stable_token_url"`
	WeChatWxACodeURL     string `mapstructure:"wechat_wxacode_url"`
	// WeChatURLLinkURL overrides the generate_urllink endpoint (tests only),
	// like the two above.
	WeChatURLLinkURL string `mapstructure:"wechat_urllink_url"`

	// InternalAPIToken authenticates the server-to-server plane
	// (X-Internal-Token header on /api/internal/*). Injected per deployment;
	// empty fails every internal request closed (401).
	InternalAPIToken           string `mapstructure:"internal_api_token"`
	RegistrationReceiptBaseURL string `mapstructure:"registration_receipt_base_url" validate:"omitempty,http_url"`

	// RedisAddr / RedisPassword / RedisDB configure the Redis connection used
	// for short-lived SMS verification codes. An unreachable Redis makes the
	// SMS endpoints fail closed (503) rather than falling back to another
	// store.
	RedisAddr     string `mapstructure:"redis_addr"`
	RedisPassword string `mapstructure:"redis_password"`
	RedisDB       int    `mapstructure:"redis_db"`
	// SMSTestMode fixes the verification code at 123456 and skips the Tencent
	// Cloud SMS HTTP call, keeping demos and automated tests deterministic
	// without real SMS.
	SMSTestMode bool `mapstructure:"auth_sms_test_mode"`

	// Tencent Cloud SMS global configuration. Missing values do not prevent
	// startup; /api/auth/sms/send returns sms_not_configured in that case.
	TencentSMSSecretID  string `mapstructure:"tencent_sms_secret_id"`
	TencentSMSSecretKey string `mapstructure:"tencent_sms_secret_key"`
	TencentSMSSDKAppID  string `mapstructure:"tencent_sms_sdk_app_id"`
	TencentSMSSignName  string `mapstructure:"tencent_sms_sign_name"`
	// TencentSMSTemplateID is the login scene's template (2716979) and the
	// fallback for a scene without one of its own.
	TencentSMSTemplateID string `mapstructure:"tencent_sms_template_id"`
	// TencentSMSTemplateIDBindPhone is the 绑定手机号 template (2739819).
	TencentSMSTemplateIDBindPhone string `mapstructure:"tencent_sms_template_id_bind_phone"`
	// TencentSMSTemplateIDResetPassword is the 找回密码 template (2716981).
	// Both scene templates declare {1}=code alone, unlike the login template's
	// {1}=code, {2}=validity minutes. An empty value falls back to
	// TencentSMSTemplateID, so a deployment that never sets it still sends
	// (with the login copy).
	TencentSMSTemplateIDResetPassword string `mapstructure:"tencent_sms_template_id_reset_password"`
	TencentSMSRegion                  string `mapstructure:"tencent_sms_region"`
	// SMSSendRateLimit / SMSVerifyRateLimit are the per-IP hourly request caps
	// for the SMS send / verify endpoints.
	SMSSendRateLimit   int `mapstructure:"sms_send_rate_limit"`
	SMSVerifyRateLimit int `mapstructure:"sms_verify_rate_limit"`
	// SMSDailyMax is the per-phone daily cap on verification-code sends (24 h
	// window). SMSSendWindowMax is the per-phone cap within one 60-second send
	// window. Both bound cost and annoyance per phone (the IP rate limits
	// above bound abuse per caller). A non-positive value falls back to the
	// store's package defaults (20 / 5).
	SMSDailyMax      int `mapstructure:"sms_daily_max"`
	SMSSendWindowMax int `mapstructure:"sms_send_window_max"`

	// Tencent Cloud COS object storage (user avatars). Missing values do not
	// prevent startup; POST /api/users/me/avatar returns cos_not_configured
	// until configured. BaseURL is the public/CDN endpoint used to build the
	// returned avatar_url (the COS box endpoint now, the CDN domain later).
	TencentCosSecretID  string `mapstructure:"tencent_cos_secret_id"`
	TencentCosSecretKey string `mapstructure:"tencent_cos_secret_key"`
	TencentCosBucket    string `mapstructure:"tencent_cos_bucket"`
	TencentCosRegion    string `mapstructure:"tencent_cos_region"`
	TencentCosBaseURL   string `mapstructure:"tencent_cos_base_url"`

	// RequireInviteCode gates registration on a valid invite code. Env
	// override is REQUIRE_INVITE_CODE; the legacy STRIDE_REQUIRE_INVITE_CODE /
	// AUTH_REQUIRE_INVITE_CODE vars are honored as aliases so existing
	// deployments keep working (see applyLegacyEnvAliases).
	RequireInviteCode bool `mapstructure:"require_invite_code"`

	// OAuthPublicBaseURL is this service's externally reachable base URL, used
	// to build third-party OAuth2 callback URLs. It is configured explicitly
	// and never derived from the request Host (which a reverse proxy can be
	// tricked into spoofing).
	OAuthPublicBaseURL string `mapstructure:"oauth_public_base_url"`
	// OAuthMockEnabled is the service-wide master switch for third-party
	// OAuth2 mock mode. A provider only mocks when this AND the application's
	// provider config `mock` flag are both true, so a misconfigured production
	// application still talks to the real brand.
	OAuthMockEnabled bool `mapstructure:"oauth_mock_enabled"`

	// LogLevel / LogFormat configure the zap logger
	// (debug|info|warning|error / json|console). LogFormat accepts "json"
	// (structured output for log aggregation) or "console" (human-readable);
	// an empty value falls back to "console" (see normalizeLogConfig).
	LogLevel  string `mapstructure:"log_level"`
	LogFormat string `mapstructure:"log_format" validate:"omitempty,oneof=json console"`
	// AppVersion is reported by /health and the admin stats endpoint.
	AppVersion string `mapstructure:"app_version"`
}

// Load reads the YAML config file and applies environment overrides via
// x/viper.MustLoadConfig. An empty configPath falls back to the CONFIG_PATH
// environment variable and finally to /etc/viper.yml. The x loader panics on
// fatal config errors (missing file, unmarshal, validation); Load recovers the
// panic into a returned error so the CLI prints a single "error: ..." line.
func Load(configPath string) (cfg *Config, err error) {
	defer func() {
		if r := recover(); r != nil {
			cfg = nil
			err = fmt.Errorf("load config: %v", r)
		}
	}()

	cfg = &Config{}
	xviper.MustLoadConfig("", configPath, cfg)
	applyLegacyEnvAliases(cfg)
	normalizeLogConfig(cfg)
	return cfg, nil
}

// normalizeLogConfig maps an empty log_format (key absent from a custom
// deployment file) to the human-readable "console" encoder so the logger never
// crashes on an empty encoding name. "json" and "console" are the only valid
// values; anything else is rejected earlier by the validate tag on LogFormat.
func normalizeLogConfig(cfg *Config) {
	if cfg.LogFormat == "" {
		cfg.LogFormat = "console"
	}
}

// applyLegacyEnvAliases folds pre-YAML environment flags into the config so
// deployments that set the old variable names keep working during the
// migration. The new env override for RequireInviteCode is REQUIRE_INVITE_CODE;
// STRIDE_REQUIRE_INVITE_CODE / AUTH_REQUIRE_INVITE_CODE are the historical
// names.
func applyLegacyEnvAliases(cfg *Config) {
	if !cfg.RequireInviteCode {
		cfg.RequireInviteCode = strings.EqualFold(os.Getenv("STRIDE_REQUIRE_INVITE_CODE"), "true") ||
			strings.EqualFold(os.Getenv("AUTH_REQUIRE_INVITE_CODE"), "true")
	}
}

// Addr returns the host:port the server should bind to.
func (c *Config) Addr() string {
	return fmt.Sprintf("%s:%d", c.ServerHost, c.ServerPort)
}
