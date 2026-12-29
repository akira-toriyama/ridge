package memstore

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/akira-toriyama/ridge/internal/board"
)

// The fixture's stand-in for furrow's -q. The grammar's one definition lives
// furrow-side (t-ehk7) and the real provider passes the string through; this
// evaluator exists ONLY so -dump/-demo and the ui tests stay deterministic
// without a furrow binary.
//
// Every vocabulary below is a verbatim copy of what `furrow vocab` prints
// (query-is, query-presence, query-qualifiers), and every matching rule was
// measured against a real store — 2026-08-10, t-74y3. That measurement is the
// point: an approximation nobody checks drifts into inventing fields
// (`no:dep`, which furrow has never had) and into guessing (`label:u` as a
// substring, `lane:nope` as a silent zero) — and then a headless frame shows a
// board the real store would never show.
//
// Supported, at furrow's semantics:
//
//	lane:          exact and case-SENSITIVE; an unknown lane REFUSES the whole
//	               query, the way furrow exits 2 unknown-lane with candidates
//	repo:          owner/repo or the short name after the slash, compared
//	               case-insensitively; a SHORT name that resolves to no repo
//	               on the board REFUSES (furrow: exit 2 repo-unknown), while
//	               an unknown full owner/repo form is an honest 0 rows
//	               (measured). NOT a substring
//	label:/epic:   exact, case-sensitive; an unknown one is an honest 0 rows
//	id:            case-sensitive PREFIX — id:t-jv finds t-jv3j
//	title:         case-insensitive substring; QUOTED it means the whole title
//	body:          case-insensitive substring
//	is:            the whole query-is vocabulary, is:stale included
//	no:/has:       the whole query-presence vocabulary
//	bare words     case-insensitive substring; a leading - negates, and
//	               quotes hold a phrase together. A word that puts =, !=, < or
//	               > where a furrow qualifier's colon belongs (lane=ready)
//	               REFUSES in furrow's sentence; foo=bar is text
//	quoting        a value list splits on commas OUTSIDE quotes — label:"a","b"
//	               is two alternatives, label:"a,b" is one holding a literal
//	               comma. A quote may only open a part and must close it
//	               (label:a"b", label:"a"b, nee"dle" are furrow's exit 2
//	               "mismatched quotes"); "" is "empty term"; label:"" and
//	               label:, are "needs a value"; is:/no:/has: take their flags
//	               unquoted or not at all. All measured.
//
// Two divergences that are DELIBERATE, stated here so a green frame is never
// mistaken for proof of parity:
//
//   - a bare word searches title+ID where furrow searches title+body. The ID
//     leg is ridge's own affordance — pasting an id into the filter bar.
//   - is:stale and is:overdue read the wall clock. is:stale's window is the
//     board's [revisit].stale_days furrow-side; the fixture has no config,
//     so furrow's default of 30 days is hard-coded here.
//
// Everything else REFUSES — loudly and all-or-nothing, like furrow's exit 2 —
// rather than mis-evaluating it: the ordinal/date comparisons (value:>=4,
// updated:>=-2w) and the graph qualifiers (depends-on:, blocks:,
// descendant-of:, ancestor-of:). Refusing is the contract, not a gap in it: a
// fixture that guessed would let a frame lie about what the real store shows.

// staleDays is furrow's [revisit].stale_days default — the window is:stale
// measures against. The fixture reads no config, so the default is the value.
const staleDays = 30

// isStale is furrow's ONE definition of stale (core.IsStale: at least
// staleDays without an update), shared by is:stale and Revisit's stale
// signal so the fixture cannot answer the two differently at the boundary.
func isStale(t *board.Task, now time.Time) bool {
	return !t.Updated.IsZero() && now.Sub(t.Updated) >= staleDays*24*time.Hour
}

// term is one parsed token.
type term struct {
	neg  bool
	key  string // "" = bare word
	vals []qval
}

// qval is one alternative of a term, carrying its OWN quoting. The flag used
// to be term-level, so `title:x,"y"` made x an exact whole-title
// match too — one quoted alternative silently re-read every other one.
type qval struct {
	text  string
	exact bool // the value was quoted — title: then means the WHOLE title
}

// texts is the alternatives as plain strings, for the vocabulary refusals.
func (t term) texts() []string {
	out := make([]string, len(t.vals))
	for i, v := range t.vals {
		out[i] = v.text
	}
	return out
}

type parsedQuery struct {
	terms    []term
	problems []string // refusals; any entry makes the whole query invalid
}

// queryKeys is what this evaluator can honour. `is`, `no` and `has` are
// qualifiers furrow accepts but leaves out of `furrow vocab
// query-qualifiers`, which lists only the field-shaped ones.
var queryKeys = map[string]bool{
	"lane": true, "repo": true, "label": true,
	"is": true, "no": true, "has": true,
	"id": true, "epic": true, "title": true, "body": true,
}

// realButUnsupported are real furrow qualifiers (`furrow vocab
// query-qualifiers`) this evaluator cannot honour over the fixture. They earn
// a refusal that says so, rather than the "unknown key" a typo gets — a user
// who typed `value:>=4` spelled it right and deserves to be told which side
// is missing it.
var realButUnsupported = map[string]string{
	"value": "ordinal comparison", "effort": "ordinal comparison",
	"priority": "ordinal comparison", "roi": "ordinal comparison",
	"created": "date comparison", "updated": "date comparison",
	"closed": "date comparison", "start": "date comparison",
	"due": "date comparison", "depends-on": "graph traversal",
	"blocks": "graph traversal", "descendant-of": "graph traversal",
	"ancestor-of": "graph traversal",
	"follows":     "follower lookup", "assignee-repo": "assignee lookup",
}

// isValues is `furrow vocab query-is` minus the two the fixture cannot
// answer (unlaned, delegated — furrow v12), which are refused as unknown.
var isValues = map[string]bool{
	"actionable": true, "blocked": true, "stale": true, "open": true,
	"closed": true, "draft": true, "unfiled": true, "overdue": true,
}

// presenceValues is `furrow vocab query-presence` minus the fields the
// fixture does not carry (assignee-repo, follows — furrow v12) — the
// vocabulary no:/has: take. Note the plurals: furrow has `deps` and `refs`, never `dep`.
var presenceValues = map[string]bool{
	"label": true, "repo": true, "epic": true, "value": true,
	"effort": true, "deps": true, "refs": true, "checklist": true,
	"closed": true, "body": true, "due": true, "start": true, "repeat": true,
}

// queryVocab is the board-derived half of the grammar. furrow validates a
// lane and a repo name at PARSE time and exits 2 on one it cannot resolve, so
// the fixture needs the same two sets to refuse in the same places.
type queryVocab struct {
	lanes []string // in board order, as furrow lists its configured lanes
	repos []string // the full owner/repo names the board carries, sorted
}

func boardVocab(b *board.Board) queryVocab {
	var v queryVocab
	for _, l := range b.Lanes() {
		v.lanes = append(v.lanes, l.Name)
	}
	seen := map[string]bool{}
	for _, t := range b.Tasks() {
		for _, r := range t.Repos {
			if !seen[r] {
				seen[r] = true
				v.repos = append(v.repos, r)
			}
		}
	}
	sort.Strings(v.repos)
	return v
}

func (v queryVocab) knownLane(s string) bool {
	for _, l := range v.lanes {
		if l == s {
			return true
		}
	}
	return false
}

// resolveRepo maps a query value onto a repo the board actually carries.
// Measured: the full owner/repo form that no task carries answers an honest
// EMPTY set, while a SHORT name that resolves to nothing is exit 2
// repo-unknown ("use the full owner/repo form") — so only the short form
// can refuse here. The second return is the refusal text ("" = resolved).
func (v queryVocab) resolveRepo(s string) (string, string) {
	for _, r := range v.repos {
		if strings.EqualFold(r, s) {
			return r, ""
		}
	}
	if strings.Contains(s, "/") {
		return s, "" // unknown full form: matches nothing, refuses nothing
	}
	var hits []string
	for _, r := range v.repos {
		if strings.EqualFold(shortRepo(r), s) {
			hits = append(hits, r)
		}
	}
	switch len(hits) {
	case 1:
		return hits[0], ""
	case 0:
		return "", fmt.Sprintf("repo %q matches no known repo; use the full owner/repo form (known: %s)",
			s, strings.Join(v.repos, ", "))
	default:
		return "", fmt.Sprintf("repo %q is ambiguous (%s)", s, strings.Join(hits, ", "))
	}
}

func shortRepo(r string) string { return board.ShortRepoName(r) }

// tokenize splits on whitespace OUTSIDE quotes, KEEPING the quotes: the
// parser needs their positions, because furrow refuses the misplaced shapes
// (a quote opening mid-token, a closing quote with text after it) rather
// than guessing. Both quote characters work, and an unterminated one is a
// refusal (furrow: exit 2 query-parse). All measured 2026-08-10 (t-74y3).
func tokenize(s string) ([]string, error) {
	var (
		toks  []string
		cur   strings.Builder
		quote byte
	)
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			quote = c
			cur.WriteByte(c)
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			if cur.Len() > 0 {
				toks = append(toks, cur.String())
				cur.Reset()
			}
		default:
			cur.WriteByte(c)
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote in %q", s)
	}
	if cur.Len() > 0 {
		toks = append(toks, cur.String())
	}
	return toks, nil
}

// valuePart is one comma-separated alternative in a qualifier's value.
type valuePart struct {
	text   string
	quoted bool
}

// splitParts cuts a qualifier's value on commas OUTSIDE quotes — measured:
// `label:"a","b"` is two alternatives, `label:"a,b"` is ONE that holds a
// literal comma (quoting suppresses the OR split) — and enforces furrow's
// quote placement: a quote may only OPEN a part and its close must END the
// part, anything else is exit 2 "mismatched quotes".
func splitParts(tok, val string) ([]valuePart, error) {
	var (
		parts     []valuePart
		cur       strings.Builder
		quote     byte
		quoted    bool
		misplaced bool
	)
	flush := func() {
		parts = append(parts, valuePart{text: cur.String(), quoted: quoted})
		cur.Reset()
		quoted = false
	}
	for i := 0; i < len(val); i++ {
		c := val[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
				if i+1 < len(val) && val[i+1] != ',' {
					misplaced = true // `label:"a"b`
				}
				continue
			}
			cur.WriteByte(c)
		case c == '"' || c == '\'':
			if cur.Len() > 0 {
				misplaced = true // `label:a"b"`
			}
			quote, quoted = c, true
		case c == ',':
			flush()
		default:
			cur.WriteByte(c)
		}
	}
	flush()
	if misplaced {
		return nil, fmt.Errorf("mismatched quotes in %q", tok)
	}
	return parts, nil
}

// caseSensitiveKeys are the fields furrow compares byte-for-byte, so their
// values must survive parsing with their case intact — `lane:INBOX` is an
// unknown lane and `label:UI` is a different label from `label:ui`. Every
// other value (is:/no:/has:, title:, body: and a bare word) is folded here
// once, because its comparison folds anyway.
var caseSensitiveKeys = map[string]bool{
	"lane": true, "label": true, "epic": true, "id": true, "repo": true,
}

func parseQuery(s string, v queryVocab) parsedQuery {
	var q parsedQuery
	toks, err := tokenize(s)
	if err != nil {
		q.problems = append(q.problems, err.Error())
		return q
	}
	for _, tok := range toks {
		t := term{}
		text := tok
		if strings.HasPrefix(text, "-") && len(text) > 1 {
			t.neg = true
			text = text[1:]
		}
		// A token that OPENS with a quote is free text — `"lane:inbox"` is a
		// phrase, not a lane term (measured). Text after the closing quote is
		// what furrow refuses: `"label":a` is the unknown qualifier
		// `"label"`, and `"a"b` is mismatched quotes.
		if len(text) > 0 && (text[0] == '"' || text[0] == '\'') {
			closeIdx := strings.IndexByte(text[1:], text[0])
			switch {
			case closeIdx < 0:
				// tokenize guarantees pairing, so this cannot happen — but a
				// guessed phrase is exactly what this parser must never emit.
				q.problems = append(q.problems, fmt.Sprintf("mismatched quotes in %q", tok))
			case closeIdx+2 == len(text):
				inner := text[1 : 1+closeIdx]
				if inner == "" {
					q.problems = append(q.problems, fmt.Sprintf("empty term (in %q)", tok))
					continue
				}
				t.vals = []qval{{text: strings.ToLower(inner)}}
				q.terms = append(q.terms, t)
			case text[closeIdx+2] == ':':
				q.problems = append(q.problems, fmt.Sprintf(
					"unknown key %q (%s)", text[:closeIdx+2], keyList(queryKeys)))
			default:
				q.problems = append(q.problems, fmt.Sprintf("mismatched quotes in %q", tok))
			}
			continue
		}
		k, val, isPair := strings.Cut(text, ":")
		if !isPair {
			if strings.ContainsAny(text, `"'`) {
				// nee"dle" — furrow: exit 2 mismatched quotes, never a
				// needle with quotes in it.
				q.problems = append(q.problems, fmt.Sprintf("mismatched quotes in %q", tok))
				continue
			}
			if why := missingColon(tok); why != "" {
				q.problems = append(q.problems, why)
				continue
			}
			t.vals = []qval{{text: strings.ToLower(text)}}
			q.terms = append(q.terms, t)
			continue
		}
		if strings.ContainsAny(k, `"'`) {
			q.problems = append(q.problems, fmt.Sprintf("mismatched quotes in %q", tok))
			continue
		}
		k = strings.ToLower(k)
		if !queryKeys[k] {
			if why, isReal := realButUnsupported[k]; isReal {
				q.problems = append(q.problems, fmt.Sprintf(
					"%s: %s is not supported by the fixture filter (real furrow qualifier)", k, why))
			} else {
				q.problems = append(q.problems, fmt.Sprintf("unknown key %q (%s)", k, keyList(queryKeys)))
			}
			continue
		}
		t.key = k
		parts, err := splitParts(tok, val)
		if err != nil {
			q.problems = append(q.problems, err.Error())
			continue
		}
		// is:/no:/has: read their value as ONE flag: furrow has no comma
		// alternatives for these keys (`is:open,closed` is exit 2
		// query-unknown-flag "open,closed"; the OR that does exist is
		// field-only, `lane:ready,done`). Splitting here let a headless frame
		// show a full 34/34 board for a query the real store refuses -- the
		// one thing this evaluator's head comment forbids.
		if (k == "is" || k == "no" || k == "has") && len(parts) > 1 {
			whole := valuePart{text: val}
			for _, p := range parts {
				whole.quoted = whole.quoted || p.quoted
			}
			parts = []valuePart{whole}
		}
		anyQuoted := false
		for _, p := range parts {
			if p.text == "" {
				// `label:a,` drops the empty alternative (measured); a value
				// that is NOTHING BUT empties refuses below.
				continue
			}
			if p.quoted {
				anyQuoted = true
			}
			pv := p.text
			if !caseSensitiveKeys[k] {
				pv = strings.ToLower(pv)
			}
			t.vals = append(t.vals, qval{text: pv, exact: p.quoted})
		}
		if len(t.vals) == 0 {
			// `label:` and `label:,` and `label:""` alike (measured:
			// "qualifier label: needs a value") — never a term that matches
			// everything because it holds no alternatives.
			q.problems = append(q.problems, fmt.Sprintf("%s: needs a value", k))
			continue
		}
		if anyQuoted && (k == "is" || k == "no" || k == "has") {
			// Measured: is:"open" is exit 2 query-unknown-flag — the flag
			// vocabularies are read unquoted or not at all.
			q.problems = append(q.problems, fmt.Sprintf(
				"%s: takes its flags unquoted (furrow refuses %q)", k, tok))
			continue
		}
		switch k {
		case "is":
			q.problems = refuseUnknown(t.texts(), isValues, q.problems, "is")
		case "no", "has":
			q.problems = refuseUnknown(t.texts(), presenceValues, q.problems, k)
		case "lane":
			for _, lv := range t.texts() {
				if !v.knownLane(lv) {
					q.problems = append(q.problems, fmt.Sprintf(
						"unknown lane %q (configured: %s)", lv, strings.Join(v.lanes, ", ")))
				}
			}
		case "repo":
			// Resolve each value to a repo the board carries, the way furrow
			// resolves -r / repo: BEFORE it filters. An unresolvable one
			// leaves its raw value in place, which never gets read: a problem
			// refuses the whole query.
			for i, rv := range t.vals {
				canon, why := v.resolveRepo(rv.text)
				if why != "" {
					q.problems = append(q.problems, why)
					continue
				}
				t.vals[i].text = canon
			}
		}
		if len(t.vals) > 0 {
			q.terms = append(q.terms, t)
		}
	}
	return q
}

// missingColon is furrow's refusal, word for word, of an unquoted bare word
// that spells a qualifier without its colon; "" is any other word. It asks
// about every qualifier furrow has, the ones the fixture cannot evaluate
// included: `start=x` as text would be the silent zero furrow refuses.
// furrow also refuses `meta.<key>=` for a key the board's config declares;
// the fixture has no config, so that word stays text. Measured against
// v12.0.0 on 2026-12-29 (t-6feg).
func missingColon(tok string) string {
	word := strings.TrimLeft(tok, "-")
	neg := (len(tok)-len(word))%2 == 1 // two dashes cancel
	at := strings.IndexAny(word, "=<>")
	if at < 0 {
		return ""
	}
	key, val, flip := word[:at], word[at:], false
	if k, ok := strings.CutSuffix(key, "!"); ok && val[0] == '=' {
		key, flip = k, true
	} else if v, ok := strings.CutPrefix(val, "<>"); ok {
		val, flip = v, true
	}
	key = strings.ToLower(key)
	why, unsupported := realButUnsupported[key]
	switch {
	case strings.HasSuffix(why, " comparison"):
		val = strings.TrimLeft(val, "=") // value>=3 is value:>=3
	case unsupported || queryKeys[key]:
		val = strings.TrimLeft(val, "=<>")
	default:
		return ""
	}
	if strings.Trim(val, "=<>") == "" {
		val = "<value>"
	}
	dash := map[bool]string{true: "-"}
	return fmt.Sprintf(`invalid query: %s takes a colon: write %s%s:%s, or quote the word (%s"%s") to search for that text (in %q)`,
		key, dash[neg != flip], key, val, dash[neg], word, tok)
}

// refuseUnknown records a refusal for every value outside the vocabulary —
// furrow's -q is all-or-nothing, so the fixture refuses too instead of
// silently matching nothing.
func refuseUnknown(vals []string, vocab map[string]bool, problems []string, key string) []string {
	for _, v := range vals {
		if !vocab[v] {
			problems = append(problems,
				fmt.Sprintf("%s:%s is not supported by the fixture filter (%s)", key, v, keyList(vocab)))
		}
	}
	return problems
}

func keyList(m map[string]bool) string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return strings.Join(out, "|")
}

// match reports whether a task satisfies the whole query: every term must
// hold (a negated term must NOT hold), and within a term any value may.
func (q parsedQuery) match(t *board.Task, g *board.Graph) bool {
	for _, tm := range q.terms {
		if tm.matches(t, g) == tm.neg {
			return false
		}
	}
	return true
}

func (t term) matches(task *board.Task, g *board.Graph) bool {
	for _, v := range t.vals {
		if t.matchOne(task, g, v) {
			return true
		}
	}
	return false
}

func (t term) matchOne(task *board.Task, g *board.Graph, qv qval) bool {
	v := qv.text
	switch t.key {
	case "":
		return strings.Contains(strings.ToLower(task.Title), v) ||
			strings.Contains(strings.ToLower(task.ID), v)
	case "lane":
		return task.Status == v
	case "id":
		return strings.HasPrefix(task.ID, v)
	case "epic":
		return task.Epic == v
	case "repo":
		return containsRepo(task.Repos, v)
	case "label":
		return containsExact(task.Labels, v)
	case "title":
		lt := strings.ToLower(task.Title)
		if qv.exact {
			return lt == v
		}
		return strings.Contains(lt, v)
	case "body":
		return strings.Contains(strings.ToLower(task.Body), v)
	case "is":
		return t.matchIs(task, g, v)
	case "no":
		return !hasField(task, v)
	case "has":
		return hasField(task, v)
	}
	return false
}

func (t term) matchIs(task *board.Task, g *board.Graph, v string) bool {
	switch v {
	case "blocked":
		return len(g.BlockedBy(task.ID)) > 0
	case "actionable":
		return g.Actionable(task.ID)
	case "closed":
		return g.IsDone(task.ID)
	case "open":
		return !g.IsDone(task.ID)
	case "draft":
		return len(task.Repos) == 0
	case "unfiled":
		return task.Epic == ""
	case "overdue":
		// Measured (dev, 2026-09-27, the ridge-test board): furrow answers
		// a CLOSED task too — 11 rows, 4 of them done — so is:overdue is the
		// promise alone, as is:stale is the update window alone. The paint
		// (ui.isOverdue) is its own narrower set; card.go places the three.
		return !task.Due.IsZero() && task.Due.Before(board.Now())
	case "stale":
		// Measured: furrow flags a DONE task too — is:stale is the update
		// window alone, not "open and forgotten".
		return isStale(task, board.Now())
	}
	return false
}

func hasField(t *board.Task, field string) bool {
	switch field {
	case "repo":
		return len(t.Repos) > 0
	case "label":
		return len(t.Labels) > 0
	case "deps":
		return len(t.Deps) > 0
	case "refs":
		return len(t.Refs) > 0
	case "epic":
		return t.Epic != ""
	case "body":
		return strings.TrimSpace(t.Body) != ""
	case "checklist":
		return len(t.Checklist) > 0
	case "value":
		return t.Value > 0
	case "effort":
		return t.Effort > 0
	case "closed":
		return !t.Closed.IsZero()
	case "due":
		return !t.Due.IsZero()
	case "start":
		return !t.Start.IsZero()
	case "repeat":
		return t.Repeat != ""
	}
	return false
}

// containsExact reports an exact, case-SENSITIVE hit: furrow's label:/epic:
// compare byte-for-byte, so `label:u` finds nothing and `label:UI` finds only
// the tasks tagged with that exact capitalisation (measured 2026-08-10).
func containsExact(hay []string, needle string) bool {
	for _, h := range hay {
		if h == needle {
			return true
		}
	}
	return false
}

// containsRepo compares full repo names case-insensitively. The value has
// already been RESOLVED to a repo the board carries at parse time, which is
// where an unresolvable one was refused — so this never sees a short name.
func containsRepo(hay []string, needle string) bool {
	for _, h := range hay {
		if strings.EqualFold(h, needle) {
			return true
		}
	}
	return false
}
