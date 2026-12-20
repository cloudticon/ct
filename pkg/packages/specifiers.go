package packages

import "unicode/utf8"

// Specifier is the module specifier of an import or export-from, with the
// byte offsets of its text (quotes excluded): src[Start:End] == Path.
type Specifier struct {
	Path       string
	Start, End int
}

// Specifiers scans TypeScript source and returns the module specifiers of
// `import ... from "x"`, `export ... from "x"`, `import "x"` and `import("x")`
// in source order. Comments, strings and template literal text are skipped.
//
// Regex literals are not recognised: a quote inside one can confuse the scan.
func Specifiers(src []byte) []Specifier {
	s := &specScanner{src: src}
	s.scan(0, false)
	return s.out
}

type specScanner struct {
	src     []byte
	out     []Specifier
	pending bool // inside an import/export header, waiting for `from "x"`
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= utf8.RuneSelf
}

func isIdentPart(c byte) bool { return isIdentStart(c) || c >= '0' && c <= '9' }

// trivia returns the index of the first byte at or after i that is neither
// whitespace nor part of a comment.
func (s *specScanner) trivia(i int) int {
	for i < len(s.src) {
		switch c := s.src[i]; {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f':
			i++
		case c == '/' && i+1 < len(s.src) && s.src[i+1] == '/':
			for i < len(s.src) && s.src[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(s.src) && s.src[i+1] == '*':
			i += 2
			for i < len(s.src) && !(s.src[i] == '*' && i+1 < len(s.src) && s.src[i+1] == '/') {
				i++
			}
			i += 2
		default:
			return i
		}
	}
	return len(s.src)
}

// quoted reads a '…' or "…" string starting at i and returns the index after
// the closing quote, or len(src) when it is unterminated.
func (s *specScanner) quoted(i int) int {
	q := s.src[i]
	for i++; i < len(s.src); i++ {
		switch s.src[i] {
		case '\\':
			i++
		case q:
			return i + 1
		case '\n':
			return i
		}
	}
	return len(s.src)
}

// stringAt records the string literal at i as a specifier. It reports whether
// a terminated string was found there.
func (s *specScanner) stringAt(i int) (end int, ok bool) {
	if i >= len(s.src) || (s.src[i] != '"' && s.src[i] != '\'') {
		return i, false
	}
	end = s.quoted(i)
	if end-1 <= i || end > len(s.src) || s.src[end-1] != s.src[i] {
		return end, false
	}
	s.out = append(s.out, Specifier{Path: string(s.src[i+1 : end-1]), Start: i + 1, End: end - 1})
	return end, true
}

// template skips a template literal starting at the backtick at i, scanning
// `${…}` substitutions as code. It returns the index after the closing backtick.
func (s *specScanner) template(i int) int {
	for i++; i < len(s.src); {
		switch s.src[i] {
		case '\\':
			i += 2
		case '`':
			return i + 1
		case '$':
			if i+1 < len(s.src) && s.src[i+1] == '{' {
				i = s.scan(i+2, true)
			} else {
				i++
			}
		default:
			i++
		}
	}
	return len(s.src)
}

// scan walks code from i. With inTemplate it stops after the `}` that closes
// the substitution and returns the index after it.
func (s *specScanner) scan(i int, inTemplate bool) int {
	depth := 0
	afterDot := false // previous token was `.` or `?.`
	for {
		i = s.trivia(i)
		if i >= len(s.src) {
			return len(s.src)
		}
		c := s.src[i]
		wasDot := afterDot
		afterDot = false
		switch {
		case c == '"' || c == '\'':
			i = s.quoted(i)
		case c == '`':
			i = s.template(i)
		case c == '{':
			depth++
			i++
		case c == '}':
			i++
			if depth == 0 && inTemplate {
				return i
			}
			depth--
		case c == ';':
			s.pending = false
			i++
		case c == '.':
			afterDot = true
			i++
		case isIdentStart(c):
			start := i
			for i < len(s.src) && isIdentPart(s.src[i]) {
				i++
			}
			if wasDot {
				continue
			}
			i = s.keyword(string(s.src[start:i]), i)
		default:
			i++
		}
	}
}

// keyword handles an identifier token that is not a property name. i is the
// index after it; the returned index is where scanning resumes.
func (s *specScanner) keyword(word string, i int) int {
	switch word {
	case "import":
		j := s.trivia(i)
		if end, ok := s.stringAt(j); ok {
			s.pending = false
			return end
		}
		if j < len(s.src) && s.src[j] == '(' {
			s.pending = false
			if end, ok := s.stringAt(s.trivia(j + 1)); ok {
				return end
			}
			return j + 1
		}
		s.pending = true
	case "export":
		s.pending = true
	case "from":
		if s.pending {
			if end, ok := s.stringAt(s.trivia(i)); ok {
				s.pending = false
				return end
			}
		}
	}
	return i
}
