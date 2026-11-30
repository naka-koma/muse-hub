package tools

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

const rejectedReview = `{"verdict":"revise","summary":"Wrong total","findings":[{"id":"sum","severity":"high","target":"result","problem":"The total is wrong","evidence":"6","resolution_condition":"Use 5"}],"resolved_ids":[]}`
const acceptedReview = `{"verdict":"approve","summary":"Correct","findings":[],"resolved_ids":["sum"]}`
const repairedDraft = `{"artifact":"2 + 3 = 5","responses":[{"id":"sum","response":"Corrected the total"}]}`

func TestAgentReviewWorkflowEndings(t *testing.T) {
	for _, tc := range []struct {
		name, initial, reason string
		rounds                int
		answers, roles        []string
		failure               bool
	}{
		{"regenerate", "2 + 3 = 6", "approved", 2, []string{rejectedReview, repairedDraft, acceptedReview}, []string{"reviewer", "generator", "reviewer"}, false},
		{"limit", "2 + 3 = 6", "round_limit", 1, []string{rejectedReview}, []string{"reviewer"}, false},
		{"invalid", "2 + 3 = 6", "invalid_output", 1, []string{`{"verdict":"approve","summary":"incomplete"}`}, []string{"reviewer"}, true},
		{"unresolved finding", "2 + 3 = 6", "invalid_output", 2, []string{rejectedReview, repairedDraft, `{"verdict":"approve","summary":"Correct","findings":[],"resolved_ids":[]}`}, []string{"reviewer", "generator", "reviewer"}, true},
		{"new draft", "", "approved", 1, []string{"2 + 3 = 5", `{"verdict":"approve","summary":"Correct","findings":[],"resolved_ids":[]}`}, []string{"generator", "reviewer"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var roles []string
			out, err := runReviewWorkflow(t.Context(), reviewWorkflowInput{Task: "calculate", Criteria: "sum correctly", Artifact: tc.initial, Rounds: tc.rounds},
				func(_ context.Context, role, _, _ string) (string, string, error) {
					i := len(roles)
					roles = append(roles, role)
					if i >= len(tc.answers) {
						return "", "", errors.New("unexpected turn")
					}
					return "child", tc.answers[i], nil
				}, func(reviewWorkflowResult) error { return nil })
			if (err != nil) != tc.failure || out.Reason != tc.reason || !reflect.DeepEqual(roles, tc.roles) {
				t.Fatalf("workflow = %+v, %v; roles %v", out, err, roles)
			}
			if tc.reason == "round_limit" && len(out.Unresolved) != 1 {
				t.Fatal("open finding was lost")
			}
		})
	}
}
