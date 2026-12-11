package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/getmikan/marketplace/internal/adapter"
	"github.com/getmikan/marketplace/internal/catalog"
)

type coinso struct {
	api      string
	hc       *http.Client
	manifest catalog.Manifest
}

func (c *coinso) Info() adapter.Info {
	return adapter.Info{
		ID:           c.manifest.ID,
		Protocol:     c.manifest.Protocol,
		Version:      c.manifest.Version,
		Name:         c.manifest.Name,
		Currencies:   []string{"RUB"},
		Capabilities: []string{adapter.CapWebhook, adapter.CapBrowserCheckout},
		Settings: []adapter.Setting{
			{
				Key: "project_id", Label: adapter.Text{"ru": "ID проекта Coinso", "en": "Coinso project ID"},
				Type: "string", Required: true, Pattern: `^[0-9]{1,20}$`,
			},
			{
				Key: "secret_key", Label: adapter.Text{"ru": "Секретный ключ", "en": "Secret key"},
				Type: "string", Secret: true, Required: true, Pattern: `^[!-~]{1,200}$`,
			},
		},
		Help: adapter.Text{
			"ru": "ID проекта и Secret Key находятся в настройках проекта Coinso. Используйте именно Secret Key, а не публичный API Key. В настройках проекта укажите URL уведомлений, который показывает панель Mikan.",
			"en": "Find the project ID and Secret Key in your Coinso project settings. Use the Secret Key, not the public API Key. Set the webhook URL shown by the Mikan panel in the project settings.",
		},
	}
}

type apiError struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

func (c *coinso) request(ctx context.Context, s adapter.Settings, method, path string, query url.Values, body any, out any, auth bool) error {
	u := c.api + path
	if len(query) != 0 {
		u += "?" + query.Encode()
	}

	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}

	req, err := http.NewRequestWithContext(ctx, method, u, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth {
		req.Header.Set("Authorization", "Bearer "+s.String("secret_key"))
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, adapter.MaxBody))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		var e apiError
		_ = json.Unmarshal(raw, &e)
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			return adapter.BadCredentials("Coinso refused the Secret Key")
		case http.StatusForbidden:
			return adapter.BadCredentials("Coinso refused the project or it is not active")
		case http.StatusNotFound:
			return adapter.NotFound("Coinso has no such invoice")
		case http.StatusTooManyRequests:
			return adapter.ProviderUnavailable("Coinso rate limit reached")
		default:
			if resp.StatusCode >= 500 {
				return adapter.ProviderUnavailable(fmt.Sprintf("Coinso answered HTTP %d", resp.StatusCode))
			}
			msg := "Coinso refused the request"
			if e.Message != "" {
				msg += ": " + adapter.Truncate(e.Message, 160)
			}
			return adapter.Refused("coinso_http_"+strconv.Itoa(resp.StatusCode), msg)
		}
	}

	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return adapter.ProviderUnavailable("Coinso gave an unexpected answer")
	}
	return nil
}

var projectIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// Check queries the methods enabled for the project. Coinso does not document a
// separate "who am I" endpoint.
func (c *coinso) Check(ctx context.Context, s adapter.Settings) error {
	projectID := s.String("project_id")
	if !projectIDPattern.MatchString(projectID) {
		return adapter.BadSettings("project_id must contain digits only")
	}

	q := url.Values{"project_id": {projectID}}
	var out struct {
		Success bool `json:"success"`
	}
	if err := c.request(ctx, s, http.MethodGet, "/payment/methods", q, nil, &out, true); err != nil {
		return err
	}
	if !out.Success {
		return adapter.BadCredentials("Coinso did not accept the project settings")
	}
	return nil
}

var invoiceIDPattern = regexp.MustCompile(`^[A-Za-z0-9]{8}$`)

func (c *coinso) CreateInvoice(ctx context.Context, r adapter.InvoiceRequest) (adapter.Invoice, error) {
	if r.Currency != "RUB" {
		return adapter.Invoice{}, adapter.BadRequest("Coinso invoices must be in RUB")
	}
	if r.Amount <= 0 {
		return adapter.Invoice{}, adapter.BadRequest("amount must be positive")
	}

	projectID := r.Settings.String("project_id")
	if !projectIDPattern.MatchString(projectID) {
		return adapter.Invoice{}, adapter.BadSettings("project_id must contain digits only")
	}

	// Standard checkout lets the payer choose any method enabled for the project.
	// Coinso does not document an idempotency header.
	body := map[string]any{
		"project_id":       json.Number(projectID),
		"amount":           json.Number(adapter.FormatMinor(r.Amount)),
		"custom":           adapter.Truncate(r.IdempotencyKey, 255),
		"integration_type": "standard",
	}
	if d := strings.TrimSpace(r.Description); d != "" {
		body["description"] = adapter.Truncate(d, 255)
	}
	if r.ReturnURL != "" {
		body["success_url"] = r.ReturnURL
		body["fail_url"] = r.ReturnURL
	}
	if r.WebhookURL != "" {
		body["webhook_url"] = r.WebhookURL
	}
	if r.ReceiptEmail != "" {
		body["client_email"] = r.ReceiptEmail
	}

	var out struct {
		Success    bool   `json:"success"`
		InvoiceID  string `json:"invoice_id"`
		PaymentURL string `json:"payment_url"`
	}
	if err := c.request(ctx, r.Settings, http.MethodPost, "/payment/create", nil, body, &out, true); err != nil {
		return adapter.Invoice{}, err
	}
	if !out.Success || !invoiceIDPattern.MatchString(out.InvoiceID) || !validHTTPSURL(out.PaymentURL) {
		return adapter.Invoice{}, adapter.ProviderUnavailable("Coinso returned an invalid invoice or payment link")
	}
	return adapter.Invoice{ExternalID: out.InvoiceID, PayURL: out.PaymentURL}, nil
}

func validHTTPSURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}

type flexibleAmount string

func (f *flexibleAmount) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err == nil {
		*f = flexibleAmount(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return err
	}
	*f = flexibleAmount(n.String())
	return nil
}

func (c *coinso) Status(ctx context.Context, s adapter.Settings, externalID string) (adapter.Status, error) {
	if !invoiceIDPattern.MatchString(externalID) {
		return adapter.Status{}, adapter.BadRequest("external_id is not a Coinso invoice id")
	}

	q := url.Values{"uuid": {externalID}}
	var out struct {
		Success   bool          `json:"success"`
		Status    string        `json:"status"`
		Amount    flexibleAmount `json:"amount"`
		InvoiceID string        `json:"invoice_id"`
	}
	if err := c.request(ctx, s, http.MethodGet, "/payment/status", q, nil, &out, false); err != nil {
		return adapter.Status{}, err
	}
	if !out.Success {
		return adapter.Status{}, adapter.NotFound("Coinso has no such invoice")
	}
	if out.InvoiceID != "" && out.InvoiceID != externalID {
		return adapter.Status{}, adapter.ProviderUnavailable("Coinso answered about another invoice")
	}

	amount, ok := adapter.ParseMinor(string(out.Amount))
	if !ok {
		return adapter.Status{}, adapter.ProviderUnavailable("Coinso returned an invalid invoice amount")
	}

	// Coinso invoices are priced in RUB. Its status currency can describe the latest
	// payment rail (for example XTR or a crypto asset), while amount remains in RUB.
	st := adapter.StatusPending
	switch out.Status {
	case "paid":
		st = adapter.StatusPaid
	case "expired", "failed":
		st = adapter.StatusCanceled
	case "pending":
		st = adapter.StatusPending
	default:
		return adapter.Status{}, adapter.ProviderUnavailable("Coinso returned an unknown invoice status")
	}
	return adapter.Status{Status: st, Amount: amount, Currency: "RUB"}, nil
}

func (c *coinso) Webhook(_ context.Context, r adapter.WebhookRequest) (string, error) {
	if !validWebhookSignature(r.Settings.String("secret_key"), r.Body, r.Headers.Get("X-Signature")) {
		return "", adapter.BadRequest("the webhook signature does not match the Coinso Secret Key")
	}

	var event struct {
		Event     string `json:"event"`
		InvoiceID string `json:"invoice_id"`
	}
	if json.Unmarshal(r.Body, &event) != nil || event.Event == "" {
		return "", adapter.BadRequest("not a Coinso webhook")
	}
	if event.Event != "payment.success" && event.Event != "payment.failed" {
		return "", nil
	}
	if !invoiceIDPattern.MatchString(event.InvoiceID) {
		return "", adapter.BadRequest("Coinso webhook has no valid invoice_id")
	}
	return event.InvoiceID, nil
}

func validWebhookSignature(secret string, body []byte, signature string) bool {
	if secret == "" || signature == "" {
		return false
	}
	got, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	_, _ = m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}
