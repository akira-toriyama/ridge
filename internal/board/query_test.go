package board

import "testing"

// The -q facts QTerm encodes were measured against the real furrow binary
// (slicemode.go once held them): bare, ASCII whitespace and a comma reinterpret
// the value, and any other Unicode space or a single quote makes furrow refuse
// the query. Quoting suppresses each.
func TestQTermQuotesWhatFurrowWouldNotTakeBare(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"bbq", "label:bbq"},
		{"needs review", `label:"needs review"`},
		{"tui,cli", `label:"tui,cli"`},
		{"a\tb", "label:\"a\tb\""},
		{"全角\u3000空白", "label:\"全角\u3000空白\""},
		{"nb\u00a0sp", "label:\"nb\u00a0sp\""},
		{"it's", `label:"it's"`},
		{"", "label:"},
	} {
		if got := QTerm("label", tc.value); got != tc.want {
			t.Errorf("QTerm(label, %q) = %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestQSpellableRefusesADoubleQuote(t *testing.T) {
	if QSpellable(`say "hi"`) {
		t.Error("a value holding a double quote has no -q spelling")
	}
	if !QSpellable("needs review") || !QSpellable("") {
		t.Error("whitespace and emptiness are spellable (QTerm quotes the former)")
	}
}

// Whitespace between terms is the implicit AND; the typed query keeps its own
// text and the slice term rides after it. Empty parts vanish rather than
// leaving a stray space, and the typed text is trimmed so a trailing space
// never lands inside the composed query.
func TestQAndJoinsWithTheImplicitAnd(t *testing.T) {
	for _, tc := range []struct {
		parts []string
		want  string
	}{
		{[]string{"lane:backlog", "label:bbq"}, "lane:backlog label:bbq"},
		{[]string{"", "label:bbq"}, "label:bbq"},
		{[]string{"lane:backlog ", ""}, "lane:backlog"},
		{[]string{"  ", ""}, ""},
		{nil, ""},
	} {
		if got := QAnd(tc.parts...); got != tc.want {
			t.Errorf("QAnd(%q) = %q, want %q", tc.parts, got, tc.want)
		}
	}
}

// QFields cuts on the lexer's four separators and nothing else, and does not
// honour quotes (QFields' doc says which reader handles the fragments how).
func TestQFieldsSplitsOnlyWhereTheLexerDoes(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{"", nil},
		{"  ", nil},
		{"label:ui", []string{"label:ui"}},
		{"label:ui  is:blocked\tepic:e-1\n", []string{"label:ui", "is:blocked", "epic:e-1"}},
		{"label:\"全角\u3000空白\" is:blocked", []string{"label:\"全角\u3000空白\"", "is:blocked"}},
		{"label:\"nb\u00a0sp\" is:blocked", []string{"label:\"nb\u00a0sp\"", "is:blocked"}},
		{`label:"needs review"`, []string{`label:"needs`, `review"`}},
	} {
		got := QFields(tc.raw)
		if len(got) != len(tc.want) {
			t.Errorf("QFields(%q) = %q, want %q", tc.raw, got, tc.want)
			continue
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Errorf("QFields(%q)[%d] = %q, want %q", tc.raw, i, got[i], tc.want[i])
			}
		}
	}
}
