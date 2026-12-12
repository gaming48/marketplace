package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/getmikan/marketplace/internal/adapter"
	"github.com/getmikan/marketplace/internal/catalog"
)

const testSecret = "coinso-test-secret"

func testProvider(t *testing.T, handler http.HandlerFunc) (*coinso, func()) {
	t.Helper()
	srv := httptest.NewServer(handler)
	m, err := catalog.ParseManifest(manifestJSON)
	if err != nil {
		srv.Close()
		t.Fatal(err)
	}
	return &coinso{api: srv.URL, hc: srv.Client(), manifest: m}, srv.Close
}

func TestCoinsoCheckAndCreateInvoice(t *testing.T) {
	p, closeServer := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testSecret {
			t.Errorf("unexpected authorization header")
		}
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case "/payment/methods":
			if r.Method != http.MethodGet || r.URL.Query().Get("project_id") != "12345" {
				t.Errorf("unexpected methods request: %s %s", r.Method, r.URL.String())
			}
			_, _ = w.Write([]byte(`{"success":true,"methods":[]}`))
		case "/payment/create":
			if r.Method != http.MethodPost {
				t.Errorf("unexpected create method: %s", r.Method)
			}
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatal(err)
			}
			if body["project_id"] != float64(12345) || body["amount"] != float64(123.45) || body["amount_currency"] != "RUB" || body["integration_type"] != "standard" {
				t.Errorf("unexpected create body: %#v", body)
			}
			if _, ok := body["method"]; ok {
				t.Error("standard checkout should let the payer choose the method")
			}
			_, _ = w.Write([]byte(`{"success":true,"invoice_id":"AbCd1234","payment_url":"https://coinso.io/pay/AbCd1234"}`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	defer closeServer()

	settings := adapter.Settings{"project_id": "12345", "secret_key": testSecret}
	if err := p.Check(context.Background(), settings); err != nil {
		t.Fatalf("Check: %v", err)
	}

	inv, err := p.CreateInvoice(context.Background(), adapter.InvoiceRequest{
		Settings: settings, PaymentID: 7, IdempotencyKey: "mikan-7", Amount: 12345,
		Currency: "RUB", Description: "VPN month", ReturnURL: "https://panel.example/return",
		WebhookURL: "https://panel.example/webhook",
	})
	if err != nil {
		t.Fatalf("CreateInvoice: %v", err)
	}
	if inv.ExternalID != "AbCd1234" || inv.PayURL != "https://coinso.io/pay/AbCd1234" {
		t.Fatalf("unexpected invoice: %#v", inv)
	}
}

func TestCoinsoStatusAndWebhook(t *testing.T) {
	p, closeServer := testProvider(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/payment/status":
			id := r.URL.Query().Get("uuid")
			if r.Method != http.MethodGet || (id != "AbCd1234" && id != "TstMode1") {
				t.Errorf("unexpected status request: %s %s", r.Method, r.URL.String())
			}
			if r.Header.Get("Authorization") != "" {
				t.Error("status endpoint should not require authorization")
			}
			if r.URL.Query().Get("uuid") == "TstMode1" {
				_, _ = w.Write([]byte(`{"success":true,"invoice_id":"TstMode1","status":"paid","amount":"123.45","currency":"RUB","test_mode":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"success":true,"invoice_id":"AbCd1234","status":"paid","amount":"123.45","currency":"XTR"}`))
		default:
			http.NotFound(w, r)
		}
	})
	defer closeServer()

	st, err := p.Status(context.Background(), adapter.Settings{"secret_key": testSecret}, "AbCd1234")
	if err != nil {
		t.Fatalf("Status: %v", err)
	}
	if st.Status != adapter.StatusPaid || st.Amount != 12345 || st.Currency != "RUB" {
		t.Fatalf("unexpected status: %#v", st)
	}
	testStatus, err := p.Status(context.Background(), adapter.Settings{"secret_key": testSecret}, "TstMode1")
	if err != nil {
		t.Fatalf("test-mode Status: %v", err)
	}
	if testStatus.Status != adapter.StatusPending {
		t.Fatalf("test-mode invoice must not be marked paid: %#v", testStatus)
	}

	body := []byte(`{"event":"payment.success","invoice_id":"AbCd1234","amount":123.45,"currency":"RUB"}`)
	mac := hmac.New(sha256.New, []byte(testSecret))
	_, _ = mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	id, err := p.Webhook(context.Background(), adapter.WebhookRequest{
		Settings: adapter.Settings{"secret_key": testSecret},
		Headers:  http.Header{"X-Signature": []string{sig}},
		Body:     body,
	})
	if err != nil || id != "AbCd1234" {
		t.Fatalf("Webhook: id=%q err=%v", id, err)
	}

	_, err = p.Webhook(context.Background(), adapter.WebhookRequest{
		Settings: adapter.Settings{"secret_key": testSecret},
		Headers:  http.Header{"X-Signature": []string{"00"}},
		Body:     body,
	})
	if err == nil {
		t.Fatal("forged webhook was accepted")
	}
}

func TestCoinsoWebhookEventFiltering(t *testing.T) {
	p := &coinso{}
	settings := adapter.Settings{"secret_key": testSecret}

	sign := func(body []byte) string {
		mac := hmac.New(sha256.New, []byte(testSecret))
		_, _ = mac.Write(body)
		return hex.EncodeToString(mac.Sum(nil))
	}
	call := func(body []byte) (string, error) {
		return p.Webhook(context.Background(), adapter.WebhookRequest{
			Settings: settings,
			Headers:  http.Header{"X-Signature": []string{sign(body)}},
			Body:     body,
		})
	}

	if id, err := call([]byte(`{"event":"invoice.updated","invoice_id":"AbCd1234"}`)); err != nil || id != "" {
		t.Fatalf("unknown event should be ignored: id=%q err=%v", id, err)
	}
	if id, err := call([]byte(`{"event":"payment.failed","invoice_id":"AbCd1234"}`)); err != nil || id != "AbCd1234" {
		t.Fatalf("payment.failed should be forwarded for status verification: id=%q err=%v", id, err)
	}
	if _, err := call([]byte(`{"event":"payment.success","invoice_id":"invalid"}`)); err == nil {
		t.Fatal("webhook with malformed invoice_id was accepted")
	}
}
