package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// CheckoutSessionResult holds the created Stripe Checkout Session ID and URL.
type CheckoutSessionResult struct {
	SessionID   string
	CheckoutURL string
}

// StripeClient abstracts Stripe Checkout Session creation and refunds.
type StripeClient interface {
	IsTestMode() bool
	CreateCheckoutSession(ctx context.Context, hash, successURL, cancelURL string) (CheckoutSessionResult, error)
	RefundPaymentIntent(ctx context.Context, paymentIntentID string) (string, error)
}

// MintStripeClient abstracts Stripe Checkout Session creation for SYNTHOS Mint™.
type MintStripeClient interface {
	IsTestMode() bool
	CreateMintCheckoutSession(ctx context.Context, priceCents int64, itemID, hash, title, successURL, cancelURL string) (CheckoutSessionResult, error)
	RefundPaymentIntent(ctx context.Context, paymentIntentID string) (string, error)
}

// HTTPStripeClient talks to the Stripe REST API.
type HTTPStripeClient struct {
	SecretKey  string
	PriceCents int64
	BaseURL    string
	HTTP       *http.Client
}

// NewHTTPStripeClient validates secretKey and returns an HTTPStripeClient.
// Live keys (sk_live_ / rk_live_) are rejected unless allowLive is true.
func NewHTTPStripeClient(secretKey string, allowLive bool) (*HTTPStripeClient, error) {
	k := strings.TrimSpace(secretKey)
	if k == "" {
		return nil, errors.New("empty stripe secret key")
	}
	isTest := strings.HasPrefix(k, "sk_test_") || strings.HasPrefix(k, "rk_test_")
	isLive := strings.HasPrefix(k, "sk_live_") || strings.HasPrefix(k, "rk_live_")
	if !isTest && !isLive {
		return nil, errors.New("invalid stripe secret key prefix")
	}
	if isLive && !allowLive {
		return nil, errors.New("live stripe key requires --allow-live-payments")
	}
	return &HTTPStripeClient{
		SecretKey:  k,
		PriceCents: 134,
		BaseURL:    "https://api.stripe.com",
		HTTP:       &http.Client{Timeout: 15 * time.Second},
	}, nil
}

func (c *HTTPStripeClient) IsTestMode() bool {
	return strings.HasPrefix(c.SecretKey, "sk_test_") || strings.HasPrefix(c.SecretKey, "rk_test_")
}

func (c *HTTPStripeClient) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: 15 * time.Second}
}

func (c *HTTPStripeClient) baseURL() string {
	if c.BaseURL != "" {
		return strings.TrimRight(c.BaseURL, "/")
	}
	return "https://api.stripe.com"
}

func (c *HTTPStripeClient) CreateCheckoutSession(ctx context.Context, hash, successURL, cancelURL string) (CheckoutSessionResult, error) {
	priceCents := c.PriceCents
	if priceCents <= 0 {
		priceCents = 134
	}
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("allowed_payment_method_types[0]", "card")
	form.Set("allowed_payment_method_types[1]", "cashapp")
	form.Set("line_items[0][price_data][currency]", "usd")
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(priceCents, 10))
	form.Set("line_items[0][price_data][product_data][name]", "SYNTHOS Proof™ seal")
	form.Set("line_items[0][quantity]", "1")
	form.Set("payment_intent_data[statement_descriptor_suffix]", "PROOF")
	form.Set("metadata[hash]", hash)
	form.Set("success_url", successURL)
	form.Set("cancel_url", cancelURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return CheckoutSessionResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.SecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return CheckoutSessionResult{}, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CheckoutSessionResult{}, fmt.Errorf("stripe checkout create HTTP %d: %s", resp.StatusCode, parseStripeErrorMessage(body))
	}
	var out struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return CheckoutSessionResult{}, err
	}
	if out.ID == "" || out.URL == "" {
		return CheckoutSessionResult{}, errors.New("stripe returned empty session id or url")
	}
	return CheckoutSessionResult{SessionID: out.ID, CheckoutURL: out.URL}, nil
}

// CreateMintCheckoutSession creates a flat-fee ($5.00 default) Stripe Checkout Session for SYNTHOS Mint™.
func (c *HTTPStripeClient) CreateMintCheckoutSession(ctx context.Context, priceCents int64, itemID, hash, title, successURL, cancelURL string) (CheckoutSessionResult, error) {
	if priceCents <= 0 {
		priceCents = 500
	}
	desc := "One flat $5 fee. No subscriptions. No cut of your sales."
	if title != "" {
		desc = fmt.Sprintf("%s — %s", title, desc)
	}
	form := url.Values{}
	form.Set("mode", "payment")
	form.Set("allowed_payment_method_types[0]", "card")
	form.Set("allowed_payment_method_types[1]", "cashapp")
	form.Set("line_items[0][price_data][currency]", "usd")
	form.Set("line_items[0][price_data][unit_amount]", strconv.FormatInt(priceCents, 10))
	form.Set("line_items[0][price_data][product_data][name]", "SYNTHOS Mint™ Digital Collectible")
	form.Set("line_items[0][price_data][product_data][description]", desc)
	form.Set("line_items[0][quantity]", "1")
	form.Set("payment_intent_data[statement_descriptor_suffix]", "MINT")
	form.Set("metadata[kind]", "synthos_mint")
	form.Set("metadata[item_id]", itemID)
	form.Set("metadata[hash]", hash)
	form.Set("success_url", successURL)
	form.Set("cancel_url", cancelURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/v1/checkout/sessions", strings.NewReader(form.Encode()))
	if err != nil {
		return CheckoutSessionResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.SecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return CheckoutSessionResult{}, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return CheckoutSessionResult{}, fmt.Errorf("stripe checkout create HTTP %d: %s", resp.StatusCode, parseStripeErrorMessage(body))
	}
	var out struct {
		ID  string `json:"id"`
		URL string `json:"url"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return CheckoutSessionResult{}, err
	}
	if out.ID == "" || out.URL == "" {
		return CheckoutSessionResult{}, errors.New("stripe returned empty session id or url")
	}
	return CheckoutSessionResult{SessionID: out.ID, CheckoutURL: out.URL}, nil
}

func (c *HTTPStripeClient) RefundPaymentIntent(ctx context.Context, paymentIntentID string) (string, error) {
	if strings.TrimSpace(paymentIntentID) == "" {
		return "", errors.New("missing payment_intent for refund")
	}
	form := url.Values{}
	form.Set("payment_intent", paymentIntentID)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL()+"/v1/refunds", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.SecretKey)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := c.httpClient().Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16384))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("stripe refund HTTP %d: %s", resp.StatusCode, parseStripeErrorMessage(body))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

func parseStripeErrorMessage(body []byte) string {
	var errResp struct {
		Error struct {
			Message string `json:"message"`
			Param   string `json:"param"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &errResp); err == nil && errResp.Error.Message != "" {
		if errResp.Error.Param != "" {
			return errResp.Error.Message + " (param=" + errResp.Error.Param + ")"
		}
		return errResp.Error.Message
	}
	return "unknown stripe error"
}

// VerifyStripeSignature verifies a Stripe-Signature webhook header against
// payload and secret within a 5-minute replay tolerance.
func VerifyStripeSignature(payload []byte, sigHeader, secret string, now time.Time) error {
	if secret == "" {
		return errors.New("webhook secret not configured")
	}
	if sigHeader == "" {
		return errors.New("missing Stripe-Signature header")
	}

	var timestamp string
	var v1Sigs [][]byte
	for _, part := range strings.Split(sigHeader, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			timestamp = kv[1]
		case "v1":
			if b, err := hex.DecodeString(kv[1]); err == nil {
				v1Sigs = append(v1Sigs, b)
			}
		}
	}
	if timestamp == "" || len(v1Sigs) == 0 {
		return errors.New("malformed Stripe-Signature header")
	}

	ts, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil {
		return errors.New("invalid Stripe-Signature timestamp")
	}
	diff := now.Unix() - ts
	if diff < -300 || diff > 300 {
		return errors.New("Stripe-Signature timestamp outside tolerance")
	}

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(payload)
	expected := mac.Sum(nil)

	for _, sig := range v1Sigs {
		if hmac.Equal(sig, expected) {
			return nil
		}
	}
	return errors.New("invalid Stripe-Signature")
}
