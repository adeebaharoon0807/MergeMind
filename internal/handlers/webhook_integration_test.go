//go:build integration

package handlers

import (
	"net/http"
	"testing"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/adeebaharoon0807/MergeMind/internal/testutil"
)

func TestWebhookStoresDeliveryOnce(t *testing.T) {
	db := testutil.OpenDB(t, testutil.DatabaseURL(t))
	router := newWebhookRouter(t, repository.New(db), testSecret)
	body := `{"action":"opened","title":"a\u0000b"}`
	sig := github.Sign(testSecret, []byte(body))

	if rec := postWebhook(router, body, sig, "delivery-1", "pull_request"); rec.Code != http.StatusAccepted {
		t.Fatalf("first delivery: got %d: %s", rec.Code, rec.Body)
	}
	if rec := postWebhook(router, body, sig, "delivery-1", "pull_request"); rec.Code != http.StatusOK {
		t.Fatalf("redelivery: got %d: %s", rec.Code, rec.Body)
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
