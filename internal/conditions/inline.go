package conditions

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

var rePlaceholder = regexp.MustCompile(`\$([0-9]+)`)

// quote writes a string as an escape-string literal (E'...', valid whatever
// standard_conforming_strings is): backslashes doubled, quotes doubled, and
// % written as \x25 so upstream's %query%/%order% template substitution,
// which runs after the condition is inserted, can't touch the value.
func quote(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `'`, `''`, `%`, `\x25`)
	return "E'" + r.Replace(s) + "'"
}

// Inline returns the compiled condition with its parameters written in as
// SQL literals, for upstream's subscriber search, which takes an SQL
// expression without parameters. The SQL text comes only from Compile
// (placeholders appear nowhere else in it), and every value is an int, a
// quoted string (quote), or a text array of quoted strings.
// Compile must have started at $1.
func (c Compiled) Inline() (string, error) {
	lits := make([]string, len(c.Args))
	for i, a := range c.Args {
		switch v := a.(type) {
		case int:
			lits[i] = strconv.Itoa(v)
		case string:
			lits[i] = quote(v)
		case pq.StringArray:
			q := make([]string, len(v))
			for j, s := range v {
				q[j] = quote(s)
			}
			lits[i] = "ARRAY[" + strings.Join(q, ", ") + "]"
		default:
			return "", fmt.Errorf("can't inline %T", a)
		}
	}

	var err error
	out := rePlaceholder.ReplaceAllStringFunc(c.SQL, func(m string) string {
		n, _ := strconv.Atoi(m[1:])
		if n < 1 || n > len(lits) {
			err = fmt.Errorf("placeholder %s out of range", m)
			return m
		}
		return lits[n-1]
	})
	return out, err
}
