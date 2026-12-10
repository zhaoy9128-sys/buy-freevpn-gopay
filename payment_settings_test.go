package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestSettingsEncryptionAndValidation(t *testing.T) {
	t.Setenv("GOPAY_SETTINGS_KEY", strings.Repeat("01", 32))
	secret := "sk_test_" + strings.Repeat("x", 24)
	encrypted, err := sealSetting(secret, "test:key")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(encrypted, []byte(secret)) {
		t.Fatal("plaintext secret persisted")
	}
	got, err := openSetting(encrypted, "test:key")
	if err != nil || got != secret {
		t.Fatal("round trip failed")
	}
	if _, err = openSetting(encrypted, "live:key"); err == nil {
		t.Fatal("accepted wrong credential binding")
	}
	encrypted[len(encrypted)-1] ^= 1
	if _, err = openSetting(encrypted, "test:key"); err == nil {
		t.Fatal("accepted modified ciphertext")
	}
	c := stripeConfig{Key: secret, Webhook: "whsec_1234567890"}
	if !validStripeConfig("test", c) || validStripeConfig("live", c) {
		t.Fatal("mode validation failed")
	}
	c.Publishable = "pk_live_different"
	if validStripeConfig("test", c) {
		t.Fatal("accepted mixed mode publishable key")
	}
	t.Setenv("GOPAY_SETTINGS_KEY", "")
	if _, err = sealSetting(secret, "test:key"); err == nil {
		t.Fatal("accepted missing encryption key")
	}
}

func TestSettingsRenderDoesNotExposeSecrets(t *testing.T) {
	var out bytes.Buffer
	data := map[string]any{"View": "payments", "PaymentMode": "live", "StripeSettings": []stripeSettingsView{{Mode: "test", KeyMask: maskSetting("sk_test_sensitive_value"), WebhookMask: maskSetting("whsec_sensitive_value")}}}
	if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
		t.Fatal(err)
	}
	html := out.String()
	if strings.Contains(html, "sensitive") || strings.Count(html, `id="payments"`) != 1 || !strings.Contains(html, `type="password" name="secret_key"`) {
		t.Fatal("unsafe or missing settings form")
	}
}

func TestSandboxEntitlementSettingsRender(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		var out bytes.Buffer
		data := map[string]any{"View": "payments", "PaymentMode": "live", "AllowTestEntitlements": enabled}
		if err := newTemplates().ExecuteTemplate(&out, "admin", data); err != nil {
			t.Fatal(err)
		}
		expected := `value="0" selected`
		if enabled {
			expected = `value="1" selected`
		}
		if !strings.Contains(out.String(), expected) || !strings.Contains(out.String(), `name="action" value="test_entitlements"`) {
			t.Fatal("missing sandbox policy form or selected state")
		}
	}
}
