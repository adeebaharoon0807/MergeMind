package github

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
)

func TestCreateReviewSendsComments(t *testing.T) {
	var tokenCalls atomic.Int32
	var got ReviewRequest
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/acme/widgets/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Error(err)
		}
		_, _ = w.Write([]byte(`{"id":99,"body":"b"}`))
	})
	srv := fakeGitHub(t, &tokenCalls, mux)

	review, err := NewApp(1, testKey, srv.URL, nil).Installation(7).CreateReview(context.Background(), "acme/widgets", 7, ReviewRequest{
		CommitID: "abc", Body: "b", Event: "COMMENT",
		Comments: []ReviewComment{{Path: "a.go", Body: "c", Line: 4, Side: "RIGHT", StartLine: 2, StartSide: "RIGHT"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if review.ID != 99 || got.CommitID != "abc" || got.Event != "COMMENT" || len(got.Comments) != 1 || got.Comments[0].StartLine != 2 {
		t.Errorf("unexpected request %+v / response %+v", got, review)
	}
}

func TestUnprocessableIsDetectable(t *testing.T) {
	var tokenCalls atomic.Int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/acme/widgets/pulls/7/reviews", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		_, _ = w.Write([]byte(`{"message":"Line could not be resolved"}`))
	})
	srv := fakeGitHub(t, &tokenCalls, mux)

	_, err := NewApp(1, testKey, srv.URL, nil).Installation(7).CreateReview(context.Background(), "acme/widgets", 7, ReviewRequest{})
	if !errors.Is(err, ErrUnprocessable) {
		t.Errorf("got %v, want ErrUnprocessable", err)
	}
}

func TestChecksPermissionAndReactions(t *testing.T) {
	var tokenCalls atomic.Int32
	var patched CheckRun
	var reaction map[string]string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /repos/acme/widgets/check-runs", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"id":5}`))
	})
	mux.HandleFunc("PATCH /repos/acme/widgets/check-runs/5", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&patched)
		_, _ = w.Write([]byte(`{}`))
	})
	mux.HandleFunc("GET /repos/acme/widgets/collaborators/{user}/permission", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("user") == "stranger" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"permission":"write"}`))
	})
	mux.HandleFunc("POST /repos/acme/widgets/issues/comments/11/reactions", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&reaction)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{}`))
	})
	srv := fakeGitHub(t, &tokenCalls, mux)
	c := NewApp(1, testKey, srv.URL, nil).Installation(7)
	ctx := context.Background()

	id, err := c.CreateCheckRun(ctx, "acme/widgets", CheckRun{Name: "MergeMind", HeadSHA: "abc", Status: "in_progress"})
	if err != nil || id != 5 {
		t.Fatalf("got %d, %v", id, err)
	}
	if err := c.UpdateCheckRun(ctx, "acme/widgets", 5, CheckRun{Status: "completed", Conclusion: "neutral", Output: &CheckOutput{Title: "t"}}); err != nil {
		t.Fatal(err)
	}
	if patched.Conclusion != "neutral" || patched.Output.Title != "t" || patched.Name != "" {
		t.Errorf("unexpected patch %+v", patched)
	}

	if p, err := c.GetPermission(ctx, "acme/widgets", "dev"); err != nil || !CanWrite(p) {
		t.Errorf("got %q, %v", p, err)
	}
	if p, err := c.GetPermission(ctx, "acme/widgets", "stranger"); err != nil || p != "none" || CanWrite(p) {
		t.Errorf("a non-collaborator must report none, got %q, %v", p, err)
	}

	if err := c.AddReaction(ctx, "acme/widgets", OnIssueComment, 11, "eyes"); err != nil || reaction["content"] != "eyes" {
		t.Errorf("got %v, %v", reaction, err)
	}
}
