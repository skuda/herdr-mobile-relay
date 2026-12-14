package question

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/0cv/herdr-mobile-relay/internal/textutil"
)

var (
	claudeReviewPattern      = regexp.MustCompile(`(?i)^\s*([❯›]?)\s*(\d+)\.\s*(submit answers|cancel)\s*$`)
	claudeActiveTabPattern   = regexp.MustCompile(`\x1b\[[^m]*48[^m]*m`)
	claudeSessionRulePattern = regexp.MustCompile(`^─{3,} \S.* ─$`)
	claudeTaskCount          = regexp.MustCompile(`^\d+ tasks? \(\d+ done, (?:\d+ in progress, )?\d+ open\)$`)
	claudeTaskItem           = regexp.MustCompile(`^[◻◼✔] \S.*$`)
	claudeTaskSummary        = regexp.MustCompile(`^… \+\d+ (?:in progress|pending|completed)(?:, \d+ (?:pending|completed))*$`)
	claudeAskHeaderPattern   = regexp.MustCompile(`^Ask(?:\s+·\s+\S.*|\s{2,}\S.*)$`)
	claudeAskSummaryPattern  = regexp.MustCompile(`^(\S[^:]*):\s+(\S.*)$`)
	claudeAskCheckbox        = regexp.MustCompile(`^\s*([❯›]?)\s*(\d+)\.\s*\[([ ✔✓×xX])\]\s*(.*?)\s*$`)
	claudeAskPlaceholder     = regexp.MustCompile(`(?i)^type something(?: else)?\.?$`)
	sgrPattern               = regexp.MustCompile(`\x1b\[([0-9;]*)m`)
)

// claudeAskFooter matches the key hint row of the question form Claude Code
// shows since 2.1.339. The hints between the arrow keys and Esc change with
// the focused row, and 2.1.339 capitalizes Enter and Esc; 2.1.341 does not.
func claudeAskFooter(hint string) bool {
	parts := strings.Split(strings.ToLower(hint), " · ")
	return len(parts) >= 2 && parts[0] == "↑/↓ to navigate" && parts[len(parts)-1] == "esc to cancel"
}

// claudeSessionTail matches what a named Claude session shows below a form:
// the input rule ending in the session name, and the task panel.
func claudeSessionTail(line string) bool {
	return claudeSessionRulePattern.MatchString(line) || claudeTaskCount.MatchString(line) ||
		claudeTaskItem.MatchString(line) || claudeTaskSummary.MatchString(line)
}

// claudeAskControls returns the header and key hint lines of a question form
// that ends the screen, and the hint row, or -1 for both lines.
func claudeAskControls(lines []string) (int, int, string) {
	end := len(lines)
	for end > 0 && (lines[end-1] == "" || strings.Trim(lines[end-1], "─━═_—│| ") == "" || claudeSessionTail(lines[end-1])) {
		end--
	}
	footer, hint := footerMatching(lines[:end], claudeAskFooter)
	if footer < 0 {
		return -1, -1, ""
	}
	header := lastLineMatching(lines[:footer], claudeAskHeaderPattern)
	// In the captured forms a rule sits above the header and none below it. The
	// older form has a rule above its chat row, and the end of its wrapped hint
	// row reads as this one.
	if header < 0 || header > 0 && !pureRule.MatchString(lines[header-1]) ||
		slices.ContainsFunc(lines[header+1:footer], pureRule.MatchString) {
		return -1, -1, ""
	}
	return header, footer, hint
}

func parseClaudeAsk(p *pane, lines []string, header, footer int) *Interaction {
	current, total := claudeAskPosition(p.raw[header])
	if review := parseClaudeAskReview(lines, header, footer, current, total); review != nil {
		return review
	}
	rows := lastRun(scanRows(lines, header+1, footer, rowScan{checkboxes: true, checkbox: claudeAskCheckbox, restartAtOne: true}))
	if len(rows) < 2 {
		return nil
	}
	multi := rows[0].checkbox
	for _, row := range rows {
		if row.checkbox != multi {
			return nil
		}
	}
	submit, submitFocus, submitLabel := -1, false, ""
	for index := rows[len(rows)-1].line + 1; index < footer; index++ {
		if match := submitPattern.FindStringSubmatch(lines[index]); match != nil {
			submit, submitFocus, submitLabel = index, match[1] != "", title(match[2])
		}
	}
	if multi != (submit >= 0) {
		return nil
	}
	// The form marks its focused row; a plain numbered list has no marker.
	if !submitFocus && !slices.ContainsFunc(rows, func(row optionRow) bool { return row.focus }) {
		return nil
	}
	end := footer
	if multi {
		end = submit
	}
	compactClaudeRows(rows)
	all, focus := optionsFromRows(lines, rows, end)
	if submitFocus {
		focus = Focus{Kind: "submit"}
	}
	options, otherItem := splitOther(all)
	interaction := &Interaction{
		Kind:           "single_select",
		Question:       claudeAskQuestion(lines[header+1 : rows[0].line]),
		Options:        options,
		Other:          claudeAskOther(otherItem),
		SubmitLabel:    nextOrSubmit(current, total),
		CanGoBack:      current > 1,
		QuestionIndex:  current,
		QuestionTotal:  total,
		Focus:          focus,
		AllOptionCount: len(all),
		Agent:          "claude",
	}
	if multi {
		interaction.Kind = "multi_select"
		interaction.SubmitLabel = submitLabel
	} else if interaction.Other.Text != "" && !interaction.Other.Selected {
		// Typed text answers a single choice question only while no option is chosen.
		interaction.Other.Selected = !slices.ContainsFunc(options, func(option Option) bool { return option.Selected })
	}
	return finishInteraction(interaction)
}

// claudeAskOther reads the last row: the placeholder, or the typed answer,
// which can start with a word the placeholder pattern of older forms matches.
func claudeAskOther(item Option) Other {
	if claudeAskPlaceholder.MatchString(item.Label) {
		return Other{Selected: item.Selected}
	}
	return Other{Selected: item.Selected, Text: item.Label}
}

func claudeAskQuestion(lines []string) string {
	var parts []string
	for _, line := range lines {
		if line != "" {
			parts = append(parts, line)
		}
	}
	if len(parts) == 0 {
		return "Claude Code needs an answer"
	}
	return textutil.Compact(strings.Join(parts, " "), 1000)
}

// parseClaudeAskReview reads the last page of a form with several questions:
// one "header: answer" line per question, then Submit answers and Cancel.
func parseClaudeAskReview(lines []string, header, footer, current, total int) *Interaction {
	var options []Option
	var focus *Focus
	first := -1
	for index := header + 1; index < footer; index++ {
		match := claudeReviewPattern.FindStringSubmatch(lines[index])
		if match == nil {
			continue
		}
		if first < 0 {
			first = index
		}
		if number, _ := strconv.Atoi(match[2]); number != len(options)+1 {
			return nil
		}
		if match[1] != "" {
			focus = &Focus{Kind: "option", Index: len(options)}
		}
		options = append(options, Option{Index: len(options), Label: textutil.Compact(match[3], 500)})
	}
	if focus == nil || len(options) != 2 ||
		!strings.EqualFold(options[0].Label, "Submit answers") ||
		!strings.EqualFold(options[1].Label, "Cancel") {
		return nil
	}
	// The review is the Submit tab, after one tab per question.
	questions := 0
	if current > 1 && current == total+1 {
		questions = total
	}
	var summary []SummaryEntry
	for _, line := range lines[header+1 : first] {
		if line == "" {
			continue
		}
		match := claudeAskSummaryPattern.FindStringSubmatch(line)
		switch {
		case match != nil && (questions == 0 || len(summary) < questions):
			summary = append(summary, SummaryEntry{Question: match[1], Answer: match[2]})
		case len(summary) > 0:
			// A long answer wraps onto continuation lines.
			summary[len(summary)-1].Answer += " " + line
		default:
			return nil
		}
	}
	options[0].Description = summaryLines(summary, 1000)
	options[0].Summary = summary
	if questions == 0 {
		current = len(summary) + 1
	}
	return reviewInteraction("claude", options, *focus, current > 1, current, current)
}

// claudeAskPosition reads the tab row of a form with several questions
// ("Ask  Name ✔   Extras   Submit"). The active tab is in reverse video.
// It returns the active tab's number and the number of question tabs.
func claudeAskPosition(raw string) (int, int) {
	active := reverseVideoStart(raw)
	if active < 0 {
		return 0, 0
	}
	tabs := claudeAskTabs(cleanLine(raw))
	if len(tabs) < 2 || !strings.EqualFold(tabs[len(tabs)-1], "Submit") {
		return 0, 0
	}
	return len(claudeAskTabs(cleanLine(raw[:active]))) + 1, len(tabs) - 1
}

func claudeAskTabs(header string) []string {
	fields := columnGapPattern.Split(strings.TrimSpace(header), -1)
	if len(fields) == 0 || fields[0] != "Ask" {
		return nil
	}
	return fields[1:]
}

// reverseVideoStart returns the offset of the first SGR sequence that turns
// on reverse video (parameter 7), skipping extended color arguments such as
// the 7 in 38;5;7.
func reverseVideoStart(raw string) int {
	for _, match := range sgrPattern.FindAllStringSubmatchIndex(raw, -1) {
		params := strings.Split(raw[match[2]:match[3]], ";")
		for index := 0; index < len(params); index++ {
			switch params[index] {
			case "38", "48", "58":
				if index+1 < len(params) && params[index+1] == "5" {
					index += 2
				} else if index+1 < len(params) && params[index+1] == "2" {
					index += 4
				}
			case "7":
				return match[0]
			}
		}
	}
	return -1
}

func parseClaude(p *pane) *Interaction {
	lines := p.trimmed()
	if header, footer, _ := claudeAskControls(lines); header >= 0 {
		// A form the Ask parser rejects is no older form either.
		return parseClaudeAsk(p, lines, header, footer)
	}
	var checkboxRows []optionRow
	for index, line := range lines {
		match := checkboxPattern.FindStringSubmatch(line)
		if match == nil {
			continue
		}
		checkboxRows = append(checkboxRows, optionRow{
			line:    index,
			focus:   match[1] != "",
			checked: strings.TrimSpace(match[3]) != "",
			text:    match[4],
		})
	}
	compactClaudeRows(checkboxRows)
	submitIndex, submitFocus, submitLabel := -1, false, ""
	chatIndex, chatFocus := -1, false
	for index, line := range lines {
		if match := submitPattern.FindStringSubmatch(line); match != nil {
			submitIndex, submitFocus, submitLabel = index, match[1] != "", title(match[2])
		}
		if match := chatPattern.FindStringSubmatch(line); match != nil {
			chatIndex, chatFocus = index, match[1] != ""
		}
	}
	if len(checkboxRows) >= 2 && submitIndex >= 0 {
		end := submitIndex
		if chatIndex >= 0 && chatIndex < end {
			end = chatIndex
		}
		all, focus := optionsFromRows(lines, checkboxRows, end)
		if submitFocus {
			focus = Focus{Kind: "submit"}
		}
		if chatFocus {
			focus = Focus{Kind: "chat"}
		}
		options, otherItem := splitOther(all)
		question := prompt(lines, checkboxRows[0].line)
		current, total := claudePosition(p)
		if submitLabel == "Submit" && current > 0 && current < total {
			submitLabel = "Next"
		}
		interaction := &Interaction{
			Kind:           "multi_select",
			Question:       question,
			Options:        options,
			Other:          claudeOther(otherItem),
			SubmitLabel:    submitLabel,
			CanChat:        chatIndex >= 0,
			CanGoBack:      current > 1,
			QuestionIndex:  current,
			QuestionTotal:  total,
			Focus:          focus,
			AllOptionCount: len(all),
			Agent:          "claude",
		}
		return finishInteraction(interaction)
	}

	if chatIndex < 0 {
		return parseClaudeReview(p, lines)
	}
	rows := lastRun(scanRows(lines, 0, chatIndex, rowScan{restartAtOne: true}))
	if len(rows) < 3 {
		return nil
	}
	compactClaudeRows(rows)
	all, focus := optionsFromRows(lines, rows, chatIndex)
	if chatFocus {
		focus = Focus{Kind: "chat"}
	}
	options, otherItem := splitOther(all)
	current, total := claudePosition(p)
	interaction := &Interaction{
		Kind:           "single_select",
		Question:       prompt(lines, rows[0].line),
		Options:        options,
		Other:          claudeOther(otherItem),
		SubmitLabel:    nextOrSubmit(current, total),
		CanChat:        true,
		CanGoBack:      current > 1,
		QuestionIndex:  current,
		QuestionTotal:  total,
		Focus:          focus,
		AllOptionCount: len(all),
		Agent:          "claude",
	}
	// Leftover typed text only marks the custom answer as chosen while no
	// option row carries the confirmed selection; otherwise a stale note from
	// an earlier visit would override the real answer.
	if interaction.Other.Text != "" && !interaction.Other.Selected {
		selectedElsewhere := false
		for _, option := range options {
			if option.Selected {
				selectedElsewhere = true
				break
			}
		}
		if !selectedElsewhere {
			interaction.Other.Selected = true
		}
	}
	return finishInteraction(interaction)
}

func claudeOther(item Option) Other {
	if otherPattern.MatchString(item.Label) {
		return Other{Selected: item.Selected}
	}
	return Other{Selected: item.Selected, Text: item.Label}
}

func parseClaudeReview(p *pane, lines []string) *Interaction {
	reviewIndex := -1
	for index := len(lines) - 1; index >= 0; index-- {
		if strings.EqualFold(strings.TrimSpace(lines[index]), "Review your answers") {
			reviewIndex = index
			break
		}
	}
	if reviewIndex < 0 {
		return nil
	}

	var options []Option
	focus := Focus{Kind: "option"}
	for index := reviewIndex + 1; index < len(lines); index++ {
		match := claudeReviewPattern.FindStringSubmatch(lines[index])
		if match == nil {
			continue
		}
		number, _ := strconv.Atoi(match[2])
		if number != len(options)+1 {
			return nil
		}
		optionIndex := len(options)
		options = append(options, Option{Index: optionIndex, Label: textutil.Compact(match[3], 500)})
		if match[1] != "" {
			focus = Focus{Kind: "option", Index: optionIndex}
		}
	}
	if len(options) != 2 ||
		!strings.EqualFold(options[0].Label, "Submit answers") ||
		!strings.EqualFold(options[1].Label, "Cancel") {
		return nil
	}

	var summary []SummaryEntry
	prompt := ""
	answerOpen := false
	for _, line := range lines[reviewIndex+1:] {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "●"):
			prompt = strings.TrimSpace(strings.TrimPrefix(trimmed, "●"))
			answerOpen = false
		case strings.HasPrefix(trimmed, "→") && prompt != "":
			answer := strings.TrimSpace(strings.TrimPrefix(trimmed, "→"))
			if answer == "__other__" {
				answer = CustomAnswerPlaceholder
			}
			summary = append(summary, SummaryEntry{Question: strings.TrimSuffix(prompt, "?"), Answer: answer})
			prompt = ""
			answerOpen = true
		case trimmed == "" || claudeReviewPattern.MatchString(line):
			prompt = ""
			answerOpen = false
		case prompt != "":
			// Long prompts wrap onto continuation lines in the terminal.
			prompt += " " + trimmed
		case answerOpen && len(summary) > 0:
			summary[len(summary)-1].Answer += " " + trimmed
		}
	}
	options[0].Description = summaryLines(summary, 1000)
	options[0].Summary = summary

	current, total := claudePosition(p)
	if current < 1 || total < current {
		current = len(summary) + 1
		total = current
	}
	return reviewInteraction("claude", options, focus, strings.Contains(p.text, "←"), current, total)
}

func prompt(lines []string, firstOption int) string {
	start, end := -1, -1
	for index := firstOption - 1; index >= 0; index-- {
		line := lines[index]
		lower := strings.ToLower(line)
		boundary := line == "" || submitPattern.MatchString(line) || chatPattern.MatchString(line) ||
			strings.Contains(lower, "enter to select") ||
			(strings.Contains(line, "Submit") && strings.Contains(line, "→"))
		if boundary {
			if end >= 0 {
				break
			}
			continue
		}
		if end < 0 {
			end = index
		}
		start = index
	}
	if end < 0 {
		return "Claude Code needs an answer"
	}
	return textutil.Compact(strings.Join(lines[start:end+1], " "), 1000)
}

func claudePosition(p *pane) (int, int) {
	trimmed := p.trimmed()
	for index, raw := range p.raw {
		clean := trimmed[index]
		if !strings.Contains(clean, "→") || !strings.Contains(strings.ToLower(clean), "submit") {
			continue
		}
		active := claudeActiveTabPattern.FindStringIndex(raw)
		if active == nil {
			return 0, 0
		}
		prefix := cleanLine(raw[:active[0]])
		current := countMarks(prefix) + 1
		beforeSubmit := clean
		if index := strings.Index(strings.ToLower(beforeSubmit), "submit"); index >= 0 {
			beforeSubmit = beforeSubmit[:index]
		}
		total := countMarks(beforeSubmit)
		activeText := cleanLine(raw[active[1]:])
		if !strings.ContainsAny(activeText, "☐☒☑✓✔") || total < current {
			total++
		}
		if current >= 1 && total >= current {
			return current, total
		}
	}
	return 0, 0
}

func countMarks(value string) int {
	count := 0
	for _, char := range value {
		if strings.ContainsRune("☐☒☑✓✔", char) {
			count++
		}
	}
	return count
}

func compactClaudeRows(rows []optionRow) {
	compactRows(rows, true)
	for index := range rows {
		rows[index].text = strings.TrimSpace(rows[index].text)
	}
}
