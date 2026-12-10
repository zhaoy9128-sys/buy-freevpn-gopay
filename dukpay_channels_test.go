package main

import "testing"

func TestDukPayTinkoffDevice(t *testing.T) {
	for _, tc := range []struct{ agent, device, os string }{
		{"Mozilla/5.0 (X11; Linux x86_64)", "pc", "Windows"},
		{"Mozilla/5.0 (Linux; Android 14)", "mobile", "Android"},
		{"Mozilla/5.0 (iPhone; CPU iPhone OS 17_0)", "mobile", "iOS"},
	} {
		properties := dukPayProperties("TINKOFF_PAY", "192.0.2.1", "Test order", tc.agent, "")
		if properties["device"] != tc.device || properties["os"] != tc.os {
			t.Errorf("%q: got %s/%s, want %s/%s", tc.agent, properties["device"], properties["os"], tc.device, tc.os)
		}
	}
}

func TestDukPayDCBPhone(t *testing.T) {
	for _, input := range []string{"+7 (900) 000-00-00", "8 900 000 00 00", "9000000000"} {
		if got := dukPayMobileNumber(input); got != "+79000000000" {
			t.Errorf("%q: got %q", input, got)
		}
	}
	for _, input := range []string{"", "+1 900 000 00 00", "+7 495 000 00 00", "900000000x"} {
		if got := dukPayMobileNumber(input); got != "" {
			t.Errorf("invalid mobile number %q was accepted", input)
		}
	}
	properties := dukPayProperties("DCB", "192.0.2.1", "Test order", "", "+79000000000")
	if properties["phone"] != "+79000000000" {
		t.Error("carrier billing omitted its phone number")
	}
	if _, ok := dukPayProperties("SBP", "192.0.2.1", "Test order", "", "+79000000000")["phone"]; ok {
		t.Error("phone leaked to a channel that does not require it")
	}
}

func TestDukPayAmountPrecision(t *testing.T) {
	for raw, want := range map[string]int64{"100.000000": 10000, "1.250000": 125, "0.010000": 1, "100": 10000, "100.0": 10000} {
		got, err := parseDukPayAmount(raw)
		if err != nil || got != want {
			t.Errorf("parseDukPayAmount(%q) = %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"100.000001", "100.001000", "0.000000", "-100.000000", "1e2", "100.00x000"} {
		if _, err := parseDukPayAmount(raw); err == nil {
			t.Errorf("accepted invalid amount %q", raw)
		}
	}
	if _, err := parseAPIAmount("100.000000"); err == nil {
		t.Error("public API validation should still reject more than two decimal places")
	}
}
