//go:build integration

package handlers

import (
	"bytes"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
)

func TestWebhookStoresDeliveryOnce(t *testing.T) {
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	var logs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logs, nil))
	router := newWebhookRouterWithLogger(t, repository.New(db), testSecret, logger)
	body := `{"action":"opened","title":"a\u0000b"}`
	sig := github.Sign(testSecret, []byte(body))

	if rec := postWebhook(router, body, sig, "delivery-1", "pull_request"); rec.Code != http.StatusAccepted {
		t.Fatalf("first delivery: got %d: %s", rec.Code, rec.Body)
	}
	if rec := postWebhook(router, body, sig, "delivery-1", "pull_request"); rec.Code != http.StatusOK {
		t.Fatalf("redelivery: got %d: %s", rec.Code, rec.Body)
	}
	for _, field := range []string{
		"GitHub webhook handler started",
		"GitHub webhook signature verified",
		`"delivery_id":"delivery-1"`,
		`"event":"pull_request"`,
		`"action":"opened"`,
	} {
		if !strings.Contains(logs.String(), field) {
			t.Errorf("webhook diagnostic log is missing %q: %s", field, logs.String())
		}
	}
	if strings.Contains(logs.String(), testSecret) || strings.Contains(logs.String(), sig) {
		t.Errorf("webhook logs leaked secret material: %s", logs.String())
	}

	var deliveries []models.WebhookDelivery
	if err := db.Find(&deliveries).Error; err != nil {
		t.Fatal(err)
	}
	if len(deliveries) != 1 || deliveries[0].Event != "pull_request" || deliveries[0].Action != "opened" ||
		deliveries[0].Status != models.DeliveryReceived {
		t.Errorf("unexpected deliveries %+v", deliveries)
	}

	var outbox []models.OutboxMessage
	if err := db.Find(&outbox).Error; err != nil {
		t.Fatal(err)
	}
	if len(outbox) != 1 || outbox[0].TaskType != string(queue.TaskProcessWebhook) ||
		string(outbox[0].Payload) != `{"delivery_id": "delivery-1"}` {
		t.Errorf("unexpected outbox %+v", outbox)
	}
}

func TestWebhookAcceptsCheckSuiteRequested(t *testing.T) {
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	router := newWebhookRouter(t, repository.New(db), testSecret)
	body := `{"action":"requested"}`

	rec := postWebhook(router, body, github.Sign(testSecret, []byte(body)), "check-suite-1", "check_suite")
	if rec.Code != http.StatusAccepted {
		t.Fatalf("check_suite delivery: got %d: %s", rec.Code, rec.Body)
	}

	var delivery models.WebhookDelivery
	if err := db.Where("delivery_id = ?", "check-suite-1").First(&delivery).Error; err != nil {
		t.Fatal(err)
	}
	if delivery.Event != "check_suite" || delivery.Action != "requested" || delivery.Status != models.DeliveryReceived {
		t.Errorf("unexpected check_suite delivery %+v", delivery)
	}
}
