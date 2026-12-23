// Package rules holds a toggle's ordered rules: how they decide and what a list must look like.
package rules

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"qits.wohlben.eu/qits-toggles-goservice/internal/apigen"
)

// Rule answers Value when it matches: USER when the subject is one of UserSubjects, TIME when
// now is at or after AfterInstant, STATIC always; exactly one per toggle, always last.
type Rule struct {
	Kind         apigen.RuleKind
	Value        bool
	UserSubjects []string
	AfterInstant *time.Time
}

// Always is the STATIC rule answering value.
func Always(value bool) Rule { return Rule{Kind: apigen.RuleKindStatic, Value: value} }

// Decide is the value of the first rule that matches. No USER rule matches an empty subject.
func Decide(list []Rule, subject string, now time.Time) (bool, error) {
	for _, r := range list {
		switch r.Kind {
		case apigen.RuleKindUser:
			if subject == "" || !slices.Contains(r.UserSubjects, subject) {
				continue
			}
		case apigen.RuleKindTime:
			if r.AfterInstant == nil || now.Before(*r.AfterInstant) {
				continue
			}
		}
		return r.Value, nil
	}
	return false, errors.New("no rule matched: the list holds no STATIC rule")
}

// Bounds of a list. It is read on every evaluation.
const (
	MaxRules         = 100
	MaxSubjects      = 1000
	MaxSubjectLength = 255
)

// Problem is why a list is refused. Position is the rule it names, from 0, or nil for the whole list.
type Problem struct {
	Text     string
	Position *int32
}

// Check turns a sent list into rules, or says what is wrong with it.
func Check(sent []apigen.RuleSent) ([]Rule, *Problem) {
	if len(sent) == 0 {
		return nil, &Problem{Text: "the rule list is empty: it needs its STATIC rule, last"}
	}
	if len(sent) > MaxRules {
		return nil, &Problem{Text: fmt.Sprintf("a toggle has at most %d rules", MaxRules)}
	}
	out := make([]Rule, 0, len(sent))
	for i, s := range sent {
		last := i == len(sent)-1
		kind, text := wrong(s, last)
		if text != "" {
			return nil, &Problem{Text: text, Position: new(int32(i))}
		}
		r := Rule{Kind: kind, Value: *s.Value, AfterInstant: s.AfterInstant}
		if r.Kind == apigen.RuleKindUser {
			r.UserSubjects = s.UserSubjects
		}
		out = append(out, r)
	}
	return out, nil
}

// wrong is the rule's kind, and what is wrong with the rule.
func wrong(s apigen.RuleSent, last bool) (kind apigen.RuleKind, text string) {
	if s.Kind == nil {
		return kind, "the rule has no kind: USER, TIME or STATIC"
	}
	kind, err := apigen.ParseRuleKind(*s.Kind)
	if err != nil {
		return kind, "the rule's kind '" + *s.Kind + "' is not USER, TIME or STATIC"
	}
	if s.Value == nil {
		return kind, "the rule has no value: true or false"
	}
	subjects, instant := len(s.UserSubjects) > 0, s.AfterInstant != nil
	switch kind {
	case apigen.RuleKindStatic:
		if !last {
			return kind, "the STATIC rule must be the last one"
		}
		if subjects || instant {
			return kind, "a STATIC rule has no user subjects and no instant"
		}
		return kind, ""
	case apigen.RuleKindUser:
		if !subjects {
			return kind, "a USER rule needs at least one user subject"
		}
		if len(s.UserSubjects) > MaxSubjects {
			return kind, fmt.Sprintf("a USER rule names at most %d subjects", MaxSubjects)
		}
		if slices.ContainsFunc(s.UserSubjects, badSubject) {
			return kind, fmt.Sprintf("a user subject is blank, longer than %d characters or carries control characters", MaxSubjectLength)
		}
		if instant {
			return kind, "a USER rule has no instant"
		}
	case apigen.RuleKindTime:
		if !instant {
			return kind, "a TIME rule needs its instant"
		}
		if subjects {
			return kind, "a TIME rule has no user subjects"
		}
	}
	if last {
		return kind, "the last rule must be the STATIC one"
	}
	return kind, ""
}

func badSubject(s string) bool {
	return strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > MaxSubjectLength ||
		strings.ContainsFunc(s, unicode.IsControl)
}
