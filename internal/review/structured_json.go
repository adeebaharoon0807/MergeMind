package review

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

func decodeStructuredOutput(raw json.RawMessage, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return fmt.Errorf("decode structured response: %w", err)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("structured response contains trailing JSON")
		}
		return fmt.Errorf("decode trailing structured response: %w", err)
	}

	switch out.(type) {
	case *reviewOutput:
		return validateReviewOutput(raw)
	case *verifyOutput:
		return validateVerifyOutput(raw)
	default:
		return errors.New("unsupported structured response type")
	}
}

func validateReviewOutput(raw json.RawMessage) error {
	object, err := requiredJSONObject(raw, "summary", "findings")
	if err != nil {
		return err
	}
	var findings []json.RawMessage
	if err := json.Unmarshal(object["findings"], &findings); err != nil || findings == nil {
		return errors.New("review response findings must be an array")
	}
	for i, rawFinding := range findings {
		if _, err := requiredJSONObject(rawFinding,
			"path", "side", "start_line", "end_line", "category", "severity",
			"confidence", "title", "body", "suggestion"); err != nil {
			return fmt.Errorf("review finding %d: %w", i, err)
		}
		var finding candidate
		if err := decodeStrict(rawFinding, &finding); err != nil {
			return fmt.Errorf("review finding %d: %w", i, err)
		}
		if finding.Side != "LEFT" && finding.Side != "RIGHT" {
			return fmt.Errorf("review finding %d has an invalid side", i)
		}
		if !validCategory[finding.Category] || severityRank[finding.Severity] == 0 {
			return fmt.Errorf("review finding %d has an invalid category or severity", i)
		}
	}
	return nil
}

func validateVerifyOutput(raw json.RawMessage) error {
	object, err := requiredJSONObject(raw, "verdicts")
	if err != nil {
		return err
	}
	var verdicts []json.RawMessage
	if err := json.Unmarshal(object["verdicts"], &verdicts); err != nil || verdicts == nil {
		return errors.New("verification response verdicts must be an array")
	}
	for i, rawVerdict := range verdicts {
		if _, err := requiredJSONObject(rawVerdict, "id", "verdict", "confidence", "reason"); err != nil {
			return fmt.Errorf("verification verdict %d: %w", i, err)
		}
		var verdict verdict
		if err := decodeStrict(rawVerdict, &verdict); err != nil {
			return fmt.Errorf("verification verdict %d: %w", i, err)
		}
		if verdict.Verdict != "keep" && verdict.Verdict != "reject" {
			return fmt.Errorf("verification verdict %d has an invalid value", i)
		}
	}
	return nil
}

func requiredJSONObject(raw json.RawMessage, fields ...string) (map[string]json.RawMessage, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil || object == nil {
		return nil, errors.New("structured response must be a JSON object")
	}
	for _, field := range fields {
		value, ok := object[field]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, fmt.Errorf("structured response is missing required field %q", field)
		}
	}
	return object, nil
}

func decodeStrict(raw json.RawMessage, out any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("contains trailing JSON")
		}
		return err
	}
	return nil
}
