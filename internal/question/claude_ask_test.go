package question

import (
	"reflect"
	"testing"

	"github.com/0cv/herdr-mobile-relay/internal/question/testfixture"
)

// Claude Code 2.1.339 replaced the question form of 2.1.337: an "Ask" header,
// no "Chat about this" row, and a key hint row that starts with the arrow keys.
func TestClaudeAskForm(t *testing.T) {
	for _, tc := range []struct {
		fixture      string
		kind         string
		question     string
		labels       []string
		selected     []bool
		other        Other
		focus        Focus
		submit       string
		index, total int
		summary      []SummaryEntry
	}{
		{
			fixture: "claude-ask-single-question.ansi", kind: "single_select",
			question: "What kind of file should I create?",
			labels:   []string{"Markdown note", "Code file", "Config file"},
			selected: []bool{false, false, false},
			focus:    Focus{Kind: "option"}, submit: "Submit",
		},
		{
			fixture: "claude-ask-capitalized-footer.ansi", kind: "single_select",
			question: "What kind of file should I create?",
			labels:   []string{"Markdown note", "Code file"},
			selected: []bool{false, false},
			focus:    Focus{Kind: "option"}, submit: "Submit",
		},
		{
			fixture: "claude-ask-named-session.ansi", kind: "single_select",
			question: "What kind of file should I create?",
			labels:   []string{"Markdown note", "Code file", "Config file"},
			selected: []bool{false, false, false},
			focus:    Focus{Kind: "option"}, submit: "Submit",
		},
		{
			fixture: "claude-ask-other-typed.ansi", kind: "single_select",
			question: "What kind of file should I create?",
			labels:   []string{"Markdown note", "Code file", "Config file"},
			selected: []bool{false, false, false},
			other:    Other{Selected: true, Text: "my own answer"},
			focus:    Focus{Kind: "option", Index: 3}, submit: "Submit",
		},
		{
			fixture: "claude-ask-wrapped-question.ansi", kind: "single_select",
			question: "The worker lane for the merged pull request cannot close because its work item has a plan " +
				"subject and the tool only lets a work-item subject change to a pr subject. How should I unblock it?",
			labels:   []string{"Allow plan to pr (Recommended)", "Owner close only", "Leave it"},
			selected: []bool{false, false, false},
			focus:    Focus{Kind: "option"}, submit: "Submit",
		},
		{
			fixture: "claude-ask-multi-select.ansi", kind: "multi_select",
			question: "Which checks should I run?",
			labels:   []string{"Unit tests", "Lint", "Browser tests"},
			selected: []bool{true, false, false},
			focus:    Focus{Kind: "option"}, submit: "Submit",
		},
		{
			fixture: "claude-ask-multi-select-submit.ansi", kind: "multi_select",
			question: "Which checks should I run?",
			labels:   []string{"Unit tests", "Lint", "Browser tests"},
			selected: []bool{true, false, false},
			focus:    Focus{Kind: "submit"}, submit: "Submit",
		},
		{
			fixture: "claude-ask-multi-select-other-typed.ansi", kind: "multi_select",
			question: "Which checks should I run?",
			labels:   []string{"Unit tests", "Lint", "Browser tests"},
			selected: []bool{true, false, false},
			other:    Other{Selected: true, Text: "custom check"},
			focus:    Focus{Kind: "option", Index: 3}, submit: "Submit",
		},
		{
			fixture: "claude-ask-second-question.ansi", kind: "single_select",
			question: "Where should the result go?",
			labels:   []string{"Terminal", "File"},
			selected: []bool{false, false},
			focus:    Focus{Kind: "option"}, submit: "Submit", index: 2, total: 2,
		},
		{
			fixture: "claude-ask-multi-select-next.ansi", kind: "multi_select",
			question: "Which extras do you want?",
			labels:   []string{"Tags", "Search"},
			selected: []bool{false, false},
			focus:    Focus{Kind: "option"}, submit: "Next", index: 2, total: 2,
		},
		{
			fixture: "claude-ask-review.ansi", kind: "single_select",
			question: "Review your answers and choose what to do",
			labels:   []string{"Submit answers", "Cancel"},
			selected: []bool{false, false},
			other:    Other{Hidden: true},
			focus:    Focus{Kind: "option"}, submit: "Continue", index: 3, total: 3,
			summary: []SummaryEntry{{Question: "Language", Answer: "Python"}, {Question: "Output", Answer: "Terminal"}},
		},
		{
			fixture: "claude-ask-review-typed-answer.ansi", kind: "single_select",
			question: "Review your answers and choose what to do",
			labels:   []string{"Submit answers", "Cancel"},
			selected: []bool{false, false},
			other:    Other{Hidden: true},
			focus:    Focus{Kind: "option"}, submit: "Continue", index: 3, total: 3,
			summary: []SummaryEntry{{Question: "Name", Answer: "my typed name"}, {Question: "Extras", Answer: "Tags"}},
		},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			frame := attentionFixture(t, tc.fixture)
			classification := Classify(frame, "claude")
			interaction := classification.Interaction
			if classification.Kind != AttentionQuestion || interaction == nil {
				t.Fatalf("Classify = %+v, want a question", classification)
			}
			var labels []string
			var selected []bool
			for _, option := range interaction.Options {
				labels = append(labels, option.Label)
				selected = append(selected, option.Selected)
			}
			if interaction.Kind != tc.kind || interaction.Question != tc.question ||
				!reflect.DeepEqual(labels, tc.labels) || !reflect.DeepEqual(selected, tc.selected) ||
				interaction.Other != tc.other || interaction.Focus != tc.focus || interaction.SubmitLabel != tc.submit ||
				interaction.QuestionIndex != tc.index || interaction.QuestionTotal != tc.total ||
				interaction.CanChat || interaction.CanGoBack != (tc.index > 1) {
				t.Fatalf("interaction = %+v", *interaction)
			}
			if tc.summary != nil && !reflect.DeepEqual(interaction.Options[0].Summary, tc.summary) {
				t.Fatalf("summary = %+v, want %+v", interaction.Options[0].Summary, tc.summary)
			}
			live, reliable := ClassifyLive(frame, "claude")
			if !reliable || live.Kind != AttentionQuestion || !reflect.DeepEqual(live.Interaction, interaction) {
				t.Fatalf("ClassifyLive = %+v (reliable=%t), want %+v", live.Interaction, reliable, *interaction)
			}
		})
	}
}

// The hints between the arrow keys and Esc change with the focused row, so an
// unknown hint and a hint row wrapped on a narrow terminal still end the form.
func TestClaudeAskHintRowVariants(t *testing.T) {
	const hint = "↑/↓ to navigate · space to toggle · esc to cancel"
	frame := attentionFixture(t, "claude-ask-multi-select.ansi")
	want := Classify(frame, "claude").Interaction
	for _, replacement := range []string{
		"↑/↓ to navigate · space to toggle · n to add notes · esc to cancel",
		"↑/↓ to navigate · space to\ntoggle · esc to cancel",
	} {
		variant := testfixture.ReplaceRow(t, frame, hint, replacement)
		got := Classify(variant, "claude").Interaction
		if got == nil || got.ID != want.ID || got.Focus != want.Focus || !reflect.DeepEqual(got.Options, want.Options) {
			t.Fatalf("Classify with %q = %+v, want %+v", replacement, got, want)
		}
		live, reliable := ClassifyLive(variant, "claude")
		if !reliable || live.Interaction == nil || live.Interaction.ID != want.ID {
			t.Fatalf("ClassifyLive with %q = %+v (reliable=%t)", replacement, live, reliable)
		}
	}
}

func TestClaudeAskOptionDescriptions(t *testing.T) {
	interaction := Classify(attentionFixture(t, "claude-ask-wrapped-question.ansi"), "claude").Interaction
	if interaction == nil {
		t.Fatal("wrapped question was not parsed")
	}
	want := "A small change lets a plan subject change to a pr subject, like a work-item subject can. " +
		"The merged close then needs no owner."
	if got := interaction.Options[0].Description; got != want {
		t.Fatalf("description = %q, want %q", got, want)
	}
}

// Both plans were replayed key by key into Claude Code 2.1.346, which
// received the planned answers.
func TestPlanClaudeAskAnswers(t *testing.T) {
	single := Parse(attentionFixture(t, "claude-ask-single-question.ansi"), "claude")
	steps := PlanInput(single, InputIntent{OtherSelected: true, OtherText: "my own answer"})
	want := []InputStep{
		{Keys: []string{"Down", "Down", "Down", "Ctrl+U"}},
		{Text: "my own answer"},
		{Keys: []string{"Enter"}},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("single choice plan = %#v, want %#v", steps, want)
	}

	multi := Parse(attentionFixture(t, "claude-ask-multi-select.ansi"), "claude")
	steps = PlanInput(multi, InputIntent{Selected: []int{1}, OtherSelected: true, OtherText: "custom check"})
	want = []InputStep{
		{Keys: []string{"Enter"}},
		{Keys: []string{"Down", "Enter"}},
		{Keys: []string{"Down", "Down", "Ctrl+U"}},
		{Text: "custom check"},
		{Keys: []string{"Down", "Enter"}},
	}
	if !reflect.DeepEqual(steps, want) {
		t.Fatalf("multiple choice plan = %#v, want %#v", steps, want)
	}
}

func TestClaudeNamedSessionApproval(t *testing.T) {
	frame := attentionFixture(t, "claude-named-session-approval.ansi")
	// latestApprovalMenu reads a label from its numbered row, so a wrapped option keeps its first line.
	want := []string{
		"Yes",
		"Yes, and always allow access to /home/user/code/notes-app/examples/project-template",
		"Yes, and switch to auto mode · auto mode handles these prompts for you",
		"No",
	}
	classification := Classify(frame, "claude")
	if classification.Kind != AttentionApproval || !reflect.DeepEqual(classification.Options, want) ||
		classification.Command != "touch approval-test.txt" {
		t.Fatalf("Classify = %+v", classification)
	}
	live, reliable := ClassifyLive(frame, "claude")
	if !reliable || live.Kind != AttentionApproval || !reflect.DeepEqual(live.Options, want) ||
		ApprovalFingerprint(live) == "" {
		t.Fatalf("ClassifyLive = %+v (reliable=%t)", live, reliable)
	}
}
