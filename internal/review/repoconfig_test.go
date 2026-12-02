package review

import (
	"encoding/json"
	"strings"
	"testing"
)

func decode(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestValidateSettings(t *testing.T) {
	if errs := ValidateSettings(decode(t, `{"ignore_paths":["docs/**","*.gen.go"],"min_severity":"high","min_confidence":0.8,
		"max_comments":5,"instructions":"x","fail_check_on":"none","post_summary_when_clean":false}`)); len(errs) != 0 {
		t.Errorf("valid settings rejected: %v", errs)
	}

	errs := ValidateSettings(decode(t, `{"max_comments":500,"min_confidence":0,"min_severity":"urgent","enabled":true,
		"ignore_paths":["[bad"],"post_summary_when_clean":"yes","max_comments_typo":1}`))
	fields := map[string]bool{}
	for _, e := range errs {
		fields[e.Field] = true
	}
	for _, want := range []string{"max_comments", "min_confidence", "min_severity", "enabled", "ignore_paths[0]", "post_summary_when_clean", "max_comments_typo"} {
		if !fields[want] {
			t.Errorf("no error for %s in %v", want, errs)
		}
	}
	if errs := ValidateSettings(decode(t, `{"max_comments":2.5}`)); len(errs) != 1 {
		t.Errorf("a fraction must be refused: %v", errs)
	}
}

func TestParseRepoConfig(t *testing.T) {
	values, err := ParseRepoConfig([]byte("ignore_paths:\n  - docs/**\nmax_comments: 3\nmin_confidence: 0.9\n"))
	if err != nil {
		t.Fatal(err)
	}
	if values["max_comments"] != 3 || len(values["ignore_paths"].([]any)) != 1 {
		t.Errorf("unexpected values %v", values)
	}

	for content, want := range map[string]string{
		"max_comments: [":  "not valid YAML",
		"enabled: false\n": "enabled: is not a setting",
		"max_comments: 99": "max_comments",
	} {
		if _, err := ParseRepoConfig([]byte(content)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got %v, want %q", content, err, want)
		}
	}
	if _, err := ParseRepoConfig([]byte(strings.Repeat("#", maxRepoConfigBytes+1))); err == nil {
		t.Error("an oversized file must be refused")
	}
}

func TestEffectiveSettingsFileWins(t *testing.T) {
	dashboard := decode(t, `{"max_comments":5,"min_severity":"medium"}`)
	file, err := ParseRepoConfig([]byte("max_comments: 2\nignore_paths: [\"gen/**\"]\n"))
	if err != nil {
		t.Fatal(err)
	}

	s, sources := EffectiveSettings(dashboard, file)
	if s.MaxComments != 2 || s.MinSeverity != "medium" || len(s.IgnorePaths) != 1 || s.MinConfidence != 0.7 {
		t.Errorf("unexpected settings %+v", s)
	}
	if sources["max_comments"] != SourceFile || sources["min_severity"] != SourceDashboard ||
		sources["ignore_paths"] != SourceFile || sources["min_confidence"] != SourceDefault {
		t.Errorf("unexpected sources %v", sources)
	}
}

func TestMergePatch(t *testing.T) {
	got := MergePatch(decode(t, `{"max_comments":5,"min_severity":"medium"}`), decode(t, `{"max_comments":null,"instructions":"x"}`))
	if _, ok := got["max_comments"]; ok || got["min_severity"] != "medium" || got["instructions"] != "x" {
		t.Errorf("unexpected merge %v", got)
	}
}
