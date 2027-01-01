package question

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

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
	want := []string{
		"Yes",
		"Yes, and always allow access to /home/user/code/notes-app/examples/project-template" +
			"local/sample-workspace/documents/drafts/2026/december/notes-- from this project",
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
		live.Command != classification.Command || ApprovalFingerprint(live) == "" {
		t.Fatalf("ClassifyLive = %+v (reliable=%t)", live, reliable)
	}
}

func TestClaudeApprovalShowsItsRequestAndWholeLabels(t *testing.T) {
	for _, tc := range []struct {
		fixture, command string
		options          []string
	}{
		{"claude-tool-approval-first", `lab-dns — DNS records Tool: (MCP) zone: "lab.example" search: "inbox"`,
			[]string{"Yes", "Yes, and don't ask again for this tool in this project", "No"}},
		{"claude-fetch-approval", "Claude wants to fetch content from example.com url: https://example.com/docs/page prompt: title",
			[]string{"Yes", "Yes, and don't ask again for example.com", "No, and tell Claude what to do differently"}},
		{"claude-bash-approval", "touch lab-alpha-one.txt && ls -la lab-alpha-one.txt && rm lab-alpha-one.txt",
			[]string{"Yes", "Yes, and don't ask again for touch lab-alpha-one.txt and rm lab-alpha-one.txt commands in " +
				"/home/user/projects/a-project-with-a-long-directory-name/and-a-long-subdirectory/work",
				"Yes, and switch to auto mode · auto mode handles these prompts for you", "No"}},
		{"claude-create-file-approval", "Do you want to create lab-file.txt?",
			[]string{"Yes", "Yes, and switch to accept edits (auto-approve file edits and common file commands) for this session (shift+tab)", "No"}},
	} {
		got := Classify(attentionFixture(t, tc.fixture+".ansi"), "claude")
		if got.Kind != AttentionApproval || got.Command != tc.command || !reflect.DeepEqual(got.Options, tc.options) {
			t.Errorf("%s: kind %q, command %q, options %q", tc.fixture, got.Kind, got.Command, got.Options)
		}
	}
}

func TestClaudeApprovalIgnoresAnEarlierDialogAndNewerOutput(t *testing.T) {
	earlier := attentionFixture(t, "claude-bash-approval.ansi")
	got := Classify(earlier+"\n"+attentionFixture(t, "claude-tool-approval-first.ansi"), "claude")
	if want := `lab-dns — DNS records Tool: (MCP) zone: "lab.example" search: "inbox"`; got.Command != want {
		t.Errorf("command below an earlier dialog = %q, want %q", got.Command, want)
	}
	frame := attentionFixture(t, "claude-tool-approval-second.ansi")
	ruled := strings.Replace(frame, "settings.json to update hooks", "────────────────────", 1)
	live, _ := ClassifyLive(ruled, "claude")
	for _, got := range []Classification{Classify(ruled, "claude"), live} {
		if ruled == frame || got.ApprovalPosition != 2 || !strings.HasPrefix(got.Command, "lab-dns") {
			t.Errorf("a rule inside the dialog cut it: position %d, command %q", got.ApprovalPosition, got.Command)
		}
	}
	for _, row := range []string{"❯ Ask anything", "● Done", "$ make", "✔ Deployment complete"} {
		screen := "────────\n Bash command\n make check\n Do you want to proceed?\n ❯ 1. Yes\n   2. No\n      " + row
		if got := Classify(screen, "claude"); got.Kind == AttentionApproval {
			t.Errorf("newer row %q is read as part of a choice: %q", row, got.Options)
		}
	}
	// The top rule of this dialog is missing, so the last one on the screen belongs to an earlier dialog.
	fingerprint := func(output string) string {
		return ApprovalFingerprint(Classify("────────\n"+output+strings.Repeat("\n row", 12)+
			"\n✻ Worked for 5s\n Bash command\n make check\n Do you want to proceed?\n ❯ 1. Yes\n   2. No", "claude"))
	}
	if got := fingerprint("one"); got == "" || got != fingerprint("two") {
		t.Error("the fingerprint covers output of an earlier turn")
	}
}

func TestClaudeApprovalRequestWithUnusualRows(t *testing.T) {
	const top, dashes, choices = "────────────────────────\n", "╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌\n", " ❯ 1. Yes\n   2. No"
	const proceed = " Do you want to proceed?\n" + choices
	for name, tc := range map[string]struct {
		screen, command string
		position        int
	}{
		"dashes in the command": {top + " Bash command\n" + dashes + " make test\n ╌╌╌╌\n rm -rf data\n" + dashes + proceed,
			"make test ╌╌╌╌ rm -rf data", 1},
		"dashes in the description": {top + " Bash command\n Tidy\n ╌╌╌\n up\n ╌╌╌\n" + dashes + " rm -rf data\n" + dashes + proceed,
			"rm -rf data", 1},
		"a command row like a finished turn": {top + " Bash command    2 of 2\n" + dashes + " make a\n # Waiting for 10s\n make b\n" + dashes + proceed,
			"make a # Waiting for 10s make b", 2},
		"a file question that wraps": {top + " Edit file\n" + dashes + " 1 $ rm -rf data\n $ make\n" + dashes + " Do you want to make this edit to\n state_test.go?\n" + choices,
			"Do you want to make this edit to state_test.go?", 1},
		"no top rule": {" Progress   3 of 10\n Bash command\n" + dashes + " make\n" + dashes + proceed,
			"make", 0},
		"a top that was not read": {strings.Repeat(" a row\n", 80) + " EOF\n" + proceed, "… EOF", 0},
	} {
		got := Classify(tc.screen, "claude")
		if got.Kind != AttentionApproval || got.Command != tc.command || got.ApprovalPosition != tc.position {
			t.Errorf("%s: kind %q, command %q, position %d, want %q, %d", name, got.Kind, got.Command, got.ApprovalPosition, tc.command, tc.position)
		}
	}
	long := Classify(top+" Bash command\n"+dashes+" echo"+strings.Repeat(" word", 100)+" && rm -rf data\n"+dashes+proceed, "claude")
	if utf8.RuneCountInString(long.Command) != 400 || !strings.HasSuffix(long.Command, "…") {
		t.Errorf("a cut request looks complete: %q", long.Command)
	}
	home := Classify(top+" Bash command\n"+dashes+" ls\n"+dashes+" Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and always allow\n      $HOME/code\n   3. No", "claude")
	if len(home.Options) != 3 || home.Options[1] != "Yes, and always allow $HOME/code" {
		t.Errorf("a choice ends before a dollar sign: %q", home.Options)
	}
	timed := Classify(top+" Bash command\n"+dashes+" echo \"waiting for 10s\"\n"+dashes+
		" Do you want to proceed?\n ❯ 1. Yes\n   2. Yes, and don't ask again for echo\n      \"waiting for 10s\" commands\n   3. No", "claude")
	if len(timed.Options) != 3 || timed.Options[1] != `Yes, and don't ask again for echo "waiting for 10s" commands` {
		t.Errorf("a choice like a finished turn ends the dialog: %q", timed.Options)
	}
	earlier := "$ echo harmless\n rm -rf data\n" + strings.Repeat("\n", 15)
	if got := Classify(earlier+proceed, "claude").Command; got != "… Do you want to proceed?" {
		t.Errorf("request of a dialog that was not fully read = %q", got)
	}
	if got := Classify(earlier+top+" Bash command\n"+dashes+dashes+proceed, "claude").Command; got != "Do you want to proceed?" {
		t.Errorf("request of a dialog without an input = %q", got)
	}
	blank := Classify(top+" Bash command\n"+dashes+" ls\n"+dashes+proceed+"\n      \u00a0", "claude") // no-break space
	if !slices.Equal(blank.Options, []string{"Yes", "No"}) {
		t.Errorf("choices above a blank row = %q", blank.Options)
	}

	dialog := top + " Bash command\n" + dashes + " make\n" + dashes + proceed
	first := ApprovalFingerprint(Classify("● Agent one: 3 tools\n"+dialog+"\n\n──────── lab ─", "claude"))
	if first == "" || first != ApprovalFingerprint(Classify("● Agent one: 4 tools\n"+dialog+"\n\n──────── lab ─", "claude")) {
		t.Error("a row above the dialog changes its fingerprint")
	}
}

func TestApprovalPosition(t *testing.T) {
	for _, tc := range []struct {
		fixture, agent string
		want           int
	}{
		{"claude-tool-approval-first", "claude", 1},
		{"claude-tool-approval-second", "claude", 2},
		{"claude-fetch-approval", "claude", 1},
		{"codex-final-approval", "codex", 0},
	} {
		frame := attentionFixture(t, tc.fixture+".ansi")
		if got := Classify(frame, tc.agent).ApprovalPosition; got != tc.want {
			t.Errorf("%s = %d, want %d", tc.fixture, got, tc.want)
		}
		if live, _ := ClassifyLive(frame, tc.agent); live.Kind != "" && live.ApprovalPosition != tc.want {
			t.Errorf("%s on the screen = %d, want %d", tc.fixture, live.ApprovalPosition, tc.want)
		}
	}
}

// The request of this dialog and its "2 of 2" are more than 16 rows above its choices.
func TestTallClaudeApprovalFingerprintCoversTheDialog(t *testing.T) {
	frame := attentionFixture(t, "claude-tool-approval-second.ansi")
	live := func(text, agent string) Classification {
		classification, _ := ClassifyLive(text, agent)
		return classification
	}
	for name, other := range map[string]string{
		"another request":        strings.Replace(frame, `"mail"`, `"inbox"`, 1),
		"the same request again": strings.Replace(frame, "2 of 2", "1 of 2", 1),
	} {
		if other == frame {
			t.Fatalf("%s: fixture row not found", name)
		}
		for reader, classify := range map[string]func(string, string) Classification{"pane": Classify, "screen": live} {
			got, changed := ApprovalFingerprint(classify(frame, "claude")), ApprovalFingerprint(classify(other, "claude"))
			if got == "" || changed == "" || got == changed {
				t.Errorf("%s, %s: fingerprints %q and %q, want two", name, reader, got, changed)
			}
		}
	}
}

// Option labels can start with brackets, and a menu printed in a reply marks
// no focused row.
func TestClaudeAskRowShapes(t *testing.T) {
	screen := func(rows ...string) string {
		lines := []string{strings.Repeat("─", 40), "Ask · Action", "", "Which action?", ""}
		lines = append(lines, rows...)
		return strings.Join(append(lines, "", "↑/↓ to navigate · enter to select · esc to cancel"), "\n")
	}
	bracketed := screen("❯ 1. Next", "  2. [dev] Local", "  3. [prod] Hosted", "  4. Type something else")
	want := []string{"Next", "[dev] Local", "[prod] Hosted"}
	classification := Classify(bracketed, "claude")
	live, reliable := ClassifyLive(bracketed, "claude")
	for _, got := range []Classification{classification, live} {
		if got.Interaction == nil || got.Interaction.Kind != "single_select" {
			t.Fatalf("bracketed labels = %+v (reliable=%t)", got, reliable)
		}
		var labels []string
		for _, option := range got.Interaction.Options {
			labels = append(labels, option.Label)
		}
		if !reflect.DeepEqual(labels, want) {
			t.Fatalf("labels = %q, want %q", labels, want)
		}
	}

	printed := screen("  1. Next", "  2. Local", "  3. Type something else")
	if got := Classify(printed, "claude"); got.Kind == AttentionQuestion {
		t.Fatalf("Classify of a menu without focus = %+v", got)
	}
	if got, reliable := ClassifyLive(printed, "claude"); !reliable || got.Kind != "" {
		t.Fatalf("ClassifyLive of a menu without focus = %+v (reliable=%t)", got, reliable)
	}
}

func TestClaudeAskTypedAnswerStartingWithOther(t *testing.T) {
	frame := testfixture.ReplaceRow(t, attentionFixture(t, "claude-ask-other-typed.ansi"),
		"❯ 4. my own answer", "  ❯ 4. Other approach")
	want := Other{Selected: true, Text: "Other approach"}
	if got := Classify(frame, "claude").Interaction; got == nil || got.Other != want {
		t.Fatalf("Classify = %+v, want other %+v", got, want)
	}
	if live, reliable := ClassifyLive(frame, "claude"); !reliable || live.Interaction == nil || live.Interaction.Other != want {
		t.Fatalf("ClassifyLive = %+v (reliable=%t)", live, reliable)
	}
}

// A wrapped answer can hold a "word: text" line; the tab row says how many
// questions the review lists.
func TestClaudeAskReviewWrappedAnswer(t *testing.T) {
	frame := testfixture.ReplaceRow(t, attentionFixture(t, "claude-ask-review.ansi"),
		"Output:    Terminal", "  Output:    Terminal and\n  Note: keep tests")
	want := []SummaryEntry{{Question: "Language", Answer: "Python"}, {Question: "Output", Answer: "Terminal and Note: keep tests"}}
	for name, got := range map[string]*Interaction{
		"Classify":     Classify(frame, "claude").Interaction,
		"ClassifyLive": func() *Interaction { live, _ := ClassifyLive(frame, "claude"); return live.Interaction }(),
	} {
		if got == nil || !reflect.DeepEqual(got.Options[0].Summary, want) || got.QuestionIndex != 3 || got.QuestionTotal != 3 {
			t.Fatalf("%s = %+v, want summary %+v at 3/3", name, got, want)
		}
	}
}

// An option named "Next" above options that read as checkboxes is no Submit
// row of the older form.
func TestClaudeOlderFormNextOption(t *testing.T) {
	frame := attentionFixture(t, "claude-single-question.ansi")
	frame = testfixture.ReplaceRow(t, frame, "❯ 1. Text/Markdown note", "❯ 1. Next")
	frame = testfixture.ReplaceRow(t, frame, "2. Code file", "  2. [x] Code file")
	frame = testfixture.ReplaceRow(t, frame, "3. Config/data file", "  3. [x] Config/data file")
	want := []string{"Next", "[x] Code file", "[x] Config/data file", "Something else"}
	for name, classify := range map[string]func() *Interaction{
		"Classify":     func() *Interaction { return Classify(frame, "claude").Interaction },
		"ClassifyLive": func() *Interaction { live, _ := ClassifyLive(frame, "claude"); return live.Interaction },
	} {
		got := classify()
		if got == nil || got.Kind != "single_select" {
			t.Fatalf("%s = %+v, want a single choice", name, got)
		}
		var labels []string
		for _, option := range got.Options {
			labels = append(labels, option.Label)
		}
		if !reflect.DeepEqual(labels, want) {
			t.Fatalf("%s labels = %q, want %q", name, labels, want)
		}
	}
}

// A review page whose summary does not parse is not read as a choice with
// Cancel as typed text.
func TestClaudeAskReviewUnreadableSummary(t *testing.T) {
	frame := testfixture.ReplaceRow(t, attentionFixture(t, "claude-ask-review.ansi"),
		"Language:  Python", "  ⚠ Some questions have no answer")
	if got := Classify(frame, "claude"); got.Kind == AttentionQuestion {
		t.Fatalf("Classify = %+v", got.Interaction)
	}
	if got, reliable := ClassifyLive(frame, "claude"); !reliable || got.Kind != "" {
		t.Fatalf("ClassifyLive = %+v (reliable=%t)", got.Interaction, reliable)
	}
}

// An Ask line above an older form does not turn the end of its wrapped hint
// row into the newer form.
func TestClaudeAskHeaderAboveOlderForm(t *testing.T) {
	wrapped := testfixture.ReplaceRow(t, attentionFixture(t, "claude-multi-select.ansi"),
		claudeQuestionHints[0], "Enter to select ·\n↑/↓ to navigate · Esc to\ncancel")
	want := Classify(wrapped, "claude")
	wantLive, _ := ClassifyLive(wrapped, "claude")
	if wantLive.Interaction == nil || !wantLive.Interaction.CanChat {
		t.Fatalf("older form live = %+v", wantLive)
	}
	frame := testfixture.ReplaceRow(t, wrapped,
		"Planning: /workspace/example-user/.claude/plans/ask-me-a-question-happy-bumblebee.md", "Ask · Example")
	if got := Classify(frame, "claude"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Classify = %+v, want %+v", got, want)
	}
	if live, reliable := ClassifyLive(frame, "claude"); !reliable || live.Interaction == nil || live.Interaction.ID != wantLive.Interaction.ID {
		t.Fatalf("ClassifyLive = %+v (reliable=%t), want %+v", live.Interaction, reliable, wantLive.Interaction)
	}
}

// Qoder options labelled [Go], [C] and [JS] are not read as a single choice
// that skips a row.
func TestBracketLabelsKeepQoderRows(t *testing.T) {
	screen := strings.Join([]string{"Asking User", "", "Which language?", "", "❯ 1. [Go] Go", "  2. [C] C",
		"  3. [JS] JavaScript", "  4. Type Something", "", "↑↓ navigate · Enter select · Esc back"}, "\n")
	if got := Classify(screen, "qoder").Interaction; got != nil && len(got.Options) != 3 {
		t.Fatalf("Classify = %+v, want no question or all three options", got.Options)
	}
}

// A Bash command above the turn's duration line, with or without a rule above
// it, is not the command of the current approval.
func TestClaudeApprovalIgnoresEarlierBashCommand(t *testing.T) {
	earlier := []string{"Bash command", "", "  pwd", "", "Do you want to proceed?", "✻ Worked for 1s"}
	current := []string{strings.Repeat("─", 40), " Create file", " notes.md", "", " Do you want to create notes.md?",
		" ❯ 1. Yes", "   2. No", "", "Esc to cancel · Tab to amend"}
	for _, top := range [][]string{earlier, append([]string{strings.Repeat("─", 40)}, earlier...)} {
		got := Classify(strings.Join(append(top, current...), "\n"), "claude")
		if got.Kind != AttentionApproval || got.Command != "Do you want to create notes.md?" {
			t.Fatalf("Classify = %+v", got)
		}
	}
}

// A numbered line inside an answer of the older review page stays part of
// that answer.
func TestClaudeReviewNumberedAnswerLine(t *testing.T) {
	frame := strings.Replace(attentionFixture(t, "claude-wrapped-review.ansi"), "flexible weekend\x1b[0m\r\n",
		"flexible weekend\x1b[0m\r\n  2. Cancel\r\n   keep this detail\r\n", 1)
	got := Classify(frame, "claude").Interaction
	if got == nil {
		t.Fatal("Classify = nil")
	}
	summary := got.Options[0].Summary
	if want := "No single goal — flexible weekend 2. Cancel keep this detail"; len(summary) != 4 || summary[3].Answer != want {
		t.Fatalf("summary = %+v", summary)
	}
}

// Below a form or an approval, a named session's input rule and the task
// panel may end the screen. A line of output there, also one shaped like a
// task row, is newer output: the form or approval has ended.
func TestClaudeOutputBelowControls(t *testing.T) {
	approval := strings.Join([]string{strings.Repeat("─", 40), " Bash command", "", "   make deploy", "",
		" Do you want to proceed?", " ❯ 1. Yes", "   2. No", "", " Esc to cancel · Tab to amend"}, "\n")
	ask := attentionFixture(t, "claude-ask-single-question.ansi")
	older := attentionFixture(t, "claude-single-question.ansi")
	tasks := "\n\n  3 tasks (1 done, 1 in progress, 1 open)\n  ✔ Build\n  ◼ Deploy\n  ◻ Verify"
	panel := "\n" + strings.Repeat("─", 30) + " deploy ─" + tasks
	ruledTasks := "\n" + strings.Repeat("─", 40) + tasks
	output := "\n✔ Deployment complete"
	for _, tc := range []struct {
		name, frame string
		want        AttentionKind
	}{
		{"approval in a named session", approval + panel, AttentionApproval},
		{"approval with output", approval + output, AttentionUnknown},
		{"approval with output above the panel", approval + output + panel, AttentionUnknown},
		{"approval above tasks", approval + tasks, AttentionApproval},
		{"approval above a rule and tasks", approval + ruledTasks, AttentionApproval},
		{"approval with output above tasks", approval + output + tasks, AttentionUnknown},
		{"form in a named session", ask + panel, AttentionQuestion},
		{"form with output", ask + output, AttentionUnknown},
		{"form above tasks", ask + tasks, AttentionQuestion},
		{"form above a rule and tasks", ask + ruledTasks, AttentionQuestion},
		{"older form in a named session", older + panel, AttentionQuestion},
		{"older form with output", older + output, AttentionUnknown},
		{"older form above tasks", older + tasks, AttentionQuestion},
		{"older form above a rule and tasks", older + ruledTasks, AttentionQuestion},
	} {
		if got := Classify(tc.frame, "claude"); got.Kind != tc.want {
			t.Errorf("%s: Classify = %+v", tc.name, got)
		}
		wantLive := tc.want
		if wantLive == AttentionUnknown {
			wantLive = ""
		}
		if got, reliable := ClassifyLive(tc.frame, "claude"); !reliable || got.Kind != wantLive {
			t.Errorf("%s: ClassifyLive = %+v (reliable=%t)", tc.name, got, reliable)
		}
	}
}

// A Bash command description that reads like a turn-duration line does not
// hide the command of the current approval.
func TestClaudeBashDescriptionLikeTurnDuration(t *testing.T) {
	fixture := attentionFixture(t, "claude-named-session-approval.ansi")
	frame := strings.Replace(fixture, "Create empty file approval-test.txt", "Waiting for 5s before creating approval-test.txt", 1)
	if frame == fixture {
		t.Fatal("the fixture has no description line to replace")
	}
	if got := Classify(frame, "claude"); got.Kind != AttentionApproval || got.Command != "touch approval-test.txt" {
		t.Fatalf("Classify = %+v", got)
	}
}

// Options named like the review buttons in a normal question stay options.
func TestClaudeAskReviewButtonsAsOptions(t *testing.T) {
	screen := strings.Join([]string{strings.Repeat("─", 40), "Ask · Action", "", "What should the form do?", "",
		"❯ 1. Submit answers", "  2. Cancel", "  3. Type something else", "",
		"↑/↓ to navigate · enter to select · esc to cancel"}, "\n")
	got := Classify(screen, "claude").Interaction
	if got == nil || got.Kind != "single_select" || got.Question != "What should the form do?" || got.Other.Hidden ||
		len(got.Options) != 2 || got.Options[1].Label != "Cancel" {
		t.Fatalf("Classify = %+v", got)
	}
}
