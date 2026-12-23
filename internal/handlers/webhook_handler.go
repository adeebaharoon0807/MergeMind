package handlers

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/adeebaharoon0807/MergeMind/internal/github"
	"github.com/adeebaharoon0807/MergeMind/internal/middleware"
	"github.com/adeebaharoon0807/MergeMind/internal/models"
	"github.com/adeebaharoon0807/MergeMind/internal/queue"
	"github.com/adeebaharoon0807/MergeMind/internal/repository"
	"github.com/gin-gonic/gin"
)

// GitHub caps webhook payloads at 25 MB.
const maxWebhookBody = 25 << 20

// Column sizes in webhook_deliveries.
const maxHeaderValue = 100

// WebhookHandler stores GitHub deliveries and queues them for processing. It
// does no other work, so GitHub always gets a fast reply.
type WebhookHandler struct {
	log    *slog.Logger
	store  *repository.Store
	secret string
}

func NewWebhookHandler(log *slog.Logger, store *repository.Store, secret string) *WebhookHandler {
	return &WebhookHandler{log: log, store: store, secret: secret}
}

func (h *WebhookHandler) GitHub(c *gin.Context) {
	h.log.Info("GitHub webhook handler started",
		"request_id", c.GetString(middleware.RequestIDKey),
		"method", c.Request.Method,
		"path", c.Request.URL.Path,
	)
	if h.secret == "" || h.store == nil {
		respondError(c, http.StatusServiceUnavailable, "Webhooks are not configured")
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxWebhookBody))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(c, http.StatusRequestEntityTooLarge, "Payload too large")
			return
		}
		respondError(c, http.StatusBadRequest, "Could not read the request body")
		return
	}

	// Check the signature before looking at anything the sender controls.
	if !github.VerifySignature(h.secret, body, c.GetHeader("X-Hub-Signature-256")) {
		respondError(c, http.StatusUnauthorized, "Invalid signature")
		return
	}

	deliveryID := c.GetHeader("X-GitHub-Delivery")
	event := c.GetHeader("X-GitHub-Event")
	if deliveryID == "" || event == "" || len(deliveryID) > maxHeaderValue || len(event) > maxHeaderValue {
		respondError(c, http.StatusBadRequest, "Missing or invalid X-GitHub-Delivery or X-GitHub-Event header")
		return
	}
	if !json.Valid(body) {
		respondError(c, http.StatusBadRequest, "Payload is not valid JSON")
		return
	}

	var envelope struct {
		Action string `json:"action"`
	}
	_ = json.Unmarshal(body, &envelope)
	if len(envelope.Action) > maxHeaderValue {
		envelope.Action = envelope.Action[:maxHeaderValue]
	}
	h.log.Info("GitHub webhook signature verified",
		"request_id", c.GetString(middleware.RequestIDKey),
		"delivery_id", deliveryID,
		"event", event,
		"action", envelope.Action,
	)

	ctx := c.Request.Context()
	var created bool
	err = h.store.Transaction(ctx, func(tx *repository.Store) error {
		var err error
		created, err = tx.InsertDelivery(ctx, &models.WebhookDelivery{
			DeliveryID: deliveryID,
			Event:      event,
			Action:     envelope.Action,
			Payload:    body,
		})
		if err != nil || !created {
			return err
		}
		_, err = queue.Enqueue(ctx, tx, queue.TaskProcessWebhook, queue.ProcessWebhookPayload{DeliveryID: deliveryID}, 0)
		return err
	})
	if err != nil {
		h.log.Error("could not store webhook delivery",
			"request_id", c.GetString(middleware.RequestIDKey), "delivery_id", deliveryID, "event", event, "error", err)
		respondInternalError(c)
		return
	}

	h.log.Info("webhook received", "delivery_id", deliveryID, "event", event, "action", envelope.Action, "duplicate", !created)
	if !created {
		respondSuccess(c, http.StatusOK, gin.H{"status": "duplicate"})
		return
	}
	respondSuccess(c, http.StatusAccepted, gin.H{"status": "queued"})
}
