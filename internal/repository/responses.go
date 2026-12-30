package repository

import (
	"context"
	"encoding/json"
)

// RunResponse returns a model response saved by an earlier attempt of a run,
// or ErrNotFound.
func (s *Store) RunResponse(ctx context.Context, runID int64, key string) (json.RawMessage, error) {
	var rows []string
	err := s.db.WithContext(ctx).
		Raw("SELECT response FROM run_responses WHERE run_id = ? AND request_key = ?", runID, key).
		Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, ErrNotFound
	}
	return json.RawMessage(rows[0]), nil
}

// SaveRunResponse keeps a model response until SettleRun ends the run.
func (s *Store) SaveRunResponse(ctx context.Context, runID int64, key string, response json.RawMessage) error {
	return s.db.WithContext(ctx).Exec(
		`INSERT INTO run_responses (run_id, request_key, response) VALUES (?, ?, ?)
		 ON CONFLICT (run_id, request_key) DO NOTHING`,
		runID, key, string(response),
	).Error
}
