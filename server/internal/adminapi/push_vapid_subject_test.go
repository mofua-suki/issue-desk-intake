package adminapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

// VAPID の JWT の sub は「mailto:」を1つだけ付けた連絡先にする。webpush-go は https: で始まらない値に
// mailto: を足すので、こちらでも付けると mailto:mailto:… になり、送信先に 403 で断られていた（推定）。
func TestWebPushVAPIDSubjectHasSingleMailto(t *testing.T) {
	var subject string
	client := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		header := r.Header.Get("Authorization")
		token := strings.TrimPrefix(strings.SplitN(header, ",", 2)[0], "vapid t=")
		parts := strings.Split(token, ".")
		if len(parts) == 3 {
			raw, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err == nil {
				var claims struct {
					Sub string `json:"sub"`
				}
				if json.Unmarshal(raw, &claims) == nil {
					subject = claims.Sub
				}
			}
		}
		return &http.Response{StatusCode: 201, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
	})}
	private, public, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	s := &service{Options: Options{Now: time.Now}}
	result := s.deliverPhone(context.Background(), pushInput(t, "https://fcm.googleapis.com/test-push"), []byte(`{"title":"試験"}`), private, public, client)
	if result.err != nil || result.status != 201 || subject != "mailto:issue-desk@example.invalid" {
		t.Fatalf("status=%d err=%v subject=%q", result.status, result.err, subject)
	}
}
