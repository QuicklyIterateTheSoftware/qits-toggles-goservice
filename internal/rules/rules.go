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
)

// The kinds of a rule.
const (
	User   = "USER"   // the subject is one of UserSubjects
	Time   = "TIME"   // now is at or after AfterInstant
	Static = "STATIC" // always; exactly one per toggle, always last
)

// Rule answers Value when it matches.
type Rule struct {
	Kind         string
	Value        bool
	UserSubjects []string
	AfterInstant *time.Time
}

// Always is the STATIC rule answering value.
func Always(value bool) Rule { return Rule{Kind: Static, Value: value} }

// Decide is the value of the first rule that matches. No USER rule matches an empty subject.
func Decide(list []Rule, subject string, now time.Time) (bool, error) {
	for _, r := range list {
		switch r.Kind {
		case User:
			if subject == "" || !slices.Contains(r.UserSubjects, subject) {
				continue
			}
		case Time:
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

// Sent is a rule as a caller sent it. A nil field was absent or null.
type Sent struct {
	Kind         *string
	Value        *bool
	UserSubjects []string
	AfterInstant *time.Time
}

// Problem is why a list is refused. Position is the rule it names, from 0, or nil for the whole list.
type Problem struct {
	Text     string
	Position *int
}

// Check turns a sent list into rules, or says what is wrong with it.
func Check(sent []Sent) ([]Rule, *Problem) {
	if len(sent) == 0 {
		return nil, &Problem{Text: "the rule list is empty: it needs its STATIC rule, last"}
	}
	if len(sent) > MaxRules {
		return nil, &Problem{Text: fmt.Sprintf("a toggle has at most %d rules", MaxRules)}
	}
	out := make([]Rule, 0, len(sent))
	for i, s := range sent {
		last := i == len(sent)-1
		if text := wrong(s, last); text != "" {
			return nil, &Problem{Text: text, Position: &i}
		}
		r := Rule{Kind: *s.Kind, Value: *s.Value, AfterInstant: s.AfterInstant}
		if r.Kind == User {
			r.UserSubjects = s.UserSubjects
		}
		out = append(out, r)
	}
	return out, nil
}

func wrong(s Sent, last bool) string {
	if s.Kind == nil {
		return "the rule has no kind: USER, TIME or STATIC"
	}
	if !slices.Contains([]string{User, Time, Static}, *s.Kind) {
		return "the rule's kind '" + *s.Kind + "' is not USER, TIME or STATIC"
	}
	if s.Value == nil {
		return "the rule has no value: true or false"
	}
	subjects, instant := len(s.UserSubjects) > 0, s.AfterInstant != nil
	switch *s.Kind {
	case Static:
		if !last {
			return "the STATIC rule must be the last one"
		}
		if subjects || instant {
			return "a STATIC rule has no user subjects and no instant"
		}
		return ""
	case User:
		if !subjects {
			return "a USER rule needs at least one user subject"
		}
		if len(s.UserSubjects) > MaxSubjects {
			return fmt.Sprintf("a USER rule names at most %d subjects", MaxSubjects)
		}
		if slices.ContainsFunc(s.UserSubjects, badSubject) {
			return fmt.Sprintf("a user subject is blank, longer than %d characters or carries control characters", MaxSubjectLength)
		}
		if instant {
			return "a USER rule has no instant"
		}
	case Time:
		if !instant {
			return "a TIME rule needs its instant"
		}
		if subjects {
			return "a TIME rule has no user subjects"
		}
	}
	if last {
		return "the last rule must be the STATIC one"
	}
	return ""
}

func badSubject(s string) bool {
	return strings.TrimSpace(s) == "" || utf8.RuneCountInString(s) > MaxSubjectLength ||
		strings.ContainsFunc(s, unicode.IsControl)
}
