package llm

import "unicode/utf8"

// lettersPerToken is how many letters of one word a token is assumed to hold.
const lettersPerToken = 7

// EstimateTokens estimates how many tokens a text uses. It counts word pieces,
// numbers and symbols instead of assuming a fixed number of characters per
// token, because source code and hashes are much denser than prose. Measured
// against the gpt-oss tokenizer on real diffs it averages 16% too high and is
// at most 4% too low, so callers with a hard limit should add a margin.
func EstimateTokens(s string) int {
	n := 0
	for i := 0; i < len(s); {
		c := s[i]
		start := i
		switch {
		case isUpper(c) || isLower(c):
			// "HTTPServer" and "fooBar" split where the case changes.
			i++
			if isUpper(c) && i < len(s) && isUpper(s[i]) {
				for i < len(s) && isUpper(s[i]) {
					i++
				}
			} else {
				for i < len(s) && isLower(s[i]) {
					i++
				}
			}
			n += (i - start + lettersPerToken - 1) / lettersPerToken
		case isDigit(c):
			for i < len(s) && isDigit(s[i]) {
				i++
			}
			n += (i - start + 2) / 3
		case c == '\n':
			// A line break and the indent after it are one token.
			i++
			for i < len(s) && isBlank(s[i]) {
				i++
			}
			n++
		case isBlank(c):
			for i < len(s) && isBlank(s[i]) {
				i++
			}
			// A single space joins the word after it.
			if i-start > 1 {
				n++
			}
		case c < utf8.RuneSelf:
			i++
			if c != '\r' {
				n++
			}
		default:
			_, size := utf8.DecodeRuneInString(s[i:])
			i += size
			n += 2
		}
	}
	return n
}

// EstimateRequestTokens estimates a whole request, including the most it may
// generate, with a margin for estimation error and message framing.
func EstimateRequestTokens(maxOutput int64, parts ...string) int {
	base := 0
	for _, part := range parts {
		base += EstimateTokens(part)
	}
	return base + base/20 + 128 + int(maxOutput)
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
func isLower(c byte) bool { return c >= 'a' && c <= 'z' }
func isDigit(c byte) bool { return c >= '0' && c <= '9' }
func isBlank(c byte) bool { return c == ' ' || c == '\t' }
