package main

import (
	"regexp"
	"strings"
)

// These are review signals, not type checking or proof of a defect. Keep them
// separate from other languages' rules and ignore comments and quoted text.
var cRules = []scoreRule{
	{compileSignalPattern(`\b(?:\w*mutex_(?:lock|unlock|trylock)|\w*spin_(?:lock|unlock)|irq_(?:lock|unlock)|__?(?:disable|enable)_irq|__atomic_\w+|atomic_\w+|ATOMIC_\w+|NVIC_(?:Enable|Disable|SetPending|ClearPending)IRQ|task(?:ENTER|EXIT)_CRITICAL|port(?:ENTER|EXIT)_CRITICAL|xSemaphore\w+|k_sem_(?:take|give)|__DMB|__DSB|__ISB)\s*\(`), 24, 3},
	{compileSignalPattern(`\b(?:memcpy|memmove|memset|malloc|calloc|realloc|free|k_malloc|k_free)\s*\(|(?:->\s*\w+|\[[^]]+\]|^\*\s*\w+)\s*(?:[+*/%&|^-]?=|\+\+|--)`), 24, 26},
	{compileSignalPattern(`\b(?:ERR_(?:RET|CHECK|LOG)|APP_ERROR_CHECK|CHECK_ERR|BUILD_ASSERT|_Static_assert|static_assert|ASSERT|assert)\s*\(|\breturn\s+-E[A-Z_]+\b|\bgoto\s+\w+`), 24, 2},
	{compileSignalPattern(`\b(?:vTaskStepTick|vTaskDelay\w*|pdMS_TO_TICKS|pdTICKS_TO_MS|K_(?:TICKS|MSEC|USEC|NSEC|SECONDS|MINUTES|HOURS)|k_(?:sleep|msleep|usleep)|k_(?:ticks|ms|us|ns|cyc)_to_\w+|[A-Z][A-Z0-9_]*_TO_[A-Z0-9_]+)\s*\(|<<|>>|&=|\|=|\^=|\b0[xX][0-9a-fA-F]+[uUlL]*\b`), 24, 6},
	{compileSignalPattern(`\bNULL\b`), 14, 5},
	{compileSignalPattern(`\b(?:volatile|_Atomic)\b`), 14, 3},
	{compileSignalPattern(`^(?:#|%:)\s*(?:if|ifdef|ifndef|elif|else|endif|undef|pragma|error)\b|^(?:#|%:)\s*define\s+\w+(?:\([^)]*\))?\s+\S`), 24, 27},
	{compileSignalPattern(`^\s*(?:typedef|extern|struct|union|enum)\b`), 18, 8},
}

var cSignaturePattern = compileSignalPattern(`^(?:(?:static|inline|const|unsigned|signed|long|short|struct|enum)\s+)*[A-Za-z_]\w*[\s*]+[A-Za-z_]\w*\s*\([^;{}]*\)\s*(?:\{|;)?$`)
var cLogPattern = compileSignalPattern(`^(?:printf|fprintf|puts|LOG_[A-Z]+|LOG[VDIWE])\s*\(`)

var firmwareRules = []scoreRule{
	{compileSignalPattern(`\b(?:CONFIG_[A-Z0-9_]+|config|menuconfig|depends on|select|imply|default|range)\b|\b(?:status|reg|interrupts|interrupt-parent|pinctrl-[0-9]+|[\w-]*gpios|clock-frequency|compatible)\s*=|\b(?:MEMORY|SECTIONS|ORIGIN|LENGTH|KEEP|NOLOAD|ASSERT|ENTRY|PROVIDE)\b|\b(?:CFLAGS|CPPFLAGS|LDFLAGS|SRCS|[A-Z_]+_SRCS|[A-Z_]+_CFLAGS)\b|\b(?:target_sources(?:_ifdef)?|target_compile_\w+|target_link_\w+|add_subdirectory(?:_ifdef)?|zephyr_library_sources(?:_ifdef)?)\s*\(`), 36, 14},
}

func cLanguage(lang string) bool { return lang == "c" }

func firmwareScoring(lang string) bool {
	return lang == "kconfig" || lang == "devicetree" || lang == "linker" || lang == "make" || lang == "cmake"
}

// A small lexical mask for scoring. Preserve positions, but prevent a comment
// or literal from manufacturing a call, control boundary, or brace.
type cMask struct {
	block, comment bool
	quote          byte
}

func (s *cMask) code(text string) string {
	text = strings.TrimSuffix(text, "\r")
	out := []byte(text)
	for i := 0; i < len(text); i++ {
		c := text[i]
		if s.comment {
			out[i] = ' '
			continue
		}
		if s.block {
			out[i] = ' '
			if c == '*' && i+1 < len(text) && text[i+1] == '/' {
				out[i+1], s.block = ' ', false
				i++
			}
			continue
		}
		if s.quote != 0 {
			out[i] = ' '
			if c == '\\' && i+1 < len(text) {
				i++
				out[i] = ' '
			} else if c == s.quote {
				s.quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			s.quote, out[i] = c, '0'
		} else if c == '/' && i+1 < len(text) && text[i+1] == '*' {
			s.block, out[i], out[i+1] = true, ' ', ' '
			i++
		} else if c == '/' && i+1 < len(text) && text[i+1] == '/' {
			s.comment, out[i] = true, ' '
		}
	}
	if !strings.HasSuffix(text, "\\") {
		s.quote, s.comment = 0, false
	}
	return string(out)
}

const cIdentifierToken = `(?:[\p{L}_]|\\u[0-9a-fA-F]{4}|\\U[0-9a-fA-F]{8})(?:[\p{L}\p{N}\p{M}_]|\\u[0-9a-fA-F]{4}|\\U[0-9a-fA-F]{8})*`

var cDefinePattern = regexp.MustCompile(`^\s*(?:#|%:)\s*define\s+(` + cIdentifierToken + `)(.*)$`)

// Match preprocessing tokens, including number exponents and literal prefixes.
// Keeping punctuation tokens whole distinguishes '##' from '# #', for example.
var cTokenPattern = regexp.MustCompile(`//[^\n]*|/\*[\s\S]*?\*/|(?:u8|u|U|L)?(?:"(?:\\[\s\S]|[^"\\])*"|'(?:\\[\s\S]|[^'\\])*')|` + cIdentifierToken + `|(?:[0-9]|\.[0-9])(?:[eEpP][+-]|'[\p{L}\p{N}_]|[\p{L}\p{N}\p{M}_.])*|%:%:|>>=|<<=|\.\.\.|##|->|\+\+|--|<<|>>|<=|>=|==|!=|&&|\|\||[*/%+&^|!-]=|<:|:>|<%|%>|%:|[^\s]`)

func cDirective(code string) bool {
	return strings.HasPrefix(code, "#") || strings.HasPrefix(code, "%:")
}

// Newlines terminate directives and // comments; whitespace between a macro's
// name and '(' changes an object-like macro into a function-like macro.
func cSpacingKey(text string) string {
	var key strings.Builder
	mask := cMask{}
	continued := false
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSuffix(line, "\r")
		code := mask.code(line)
		directive := continued || cDirective(strings.TrimSpace(code))
		if match := cDefinePattern.FindStringSubmatch(code); match != nil {
			if strings.HasPrefix(match[2], "(") {
				key.WriteString("\x01function-macro\x01")
			} else {
				key.WriteString("\x01object-macro\x01")
			}
		}
		key.WriteString(line)
		if strings.HasSuffix(line, "\\") {
			key.WriteString("\x01splice\x01")
		}
		if directive || strings.Contains(line, "//") {
			key.WriteByte(1)
		}
		key.WriteByte('\n')
		continued = directive && strings.HasSuffix(line, "\\")
	}
	var tokens strings.Builder
	for _, token := range cTokenPattern.FindAllString(key.String(), -1) {
		tokens.WriteString(token)
		tokens.WriteByte(0)
	}
	return tokens.String()
}

// Fingerprint the visible structural and ordering boundaries preceding a row.
// This only establishes sameness within one hunk. Gaps and other files leave a
// moved C statement's context unverified, so they cannot make it quiet.
func prepareCReview(f *FileDiff) {
	codeRules := sourceSignals().code
	for _, h := range f.Hunks {
		for _, side := range []int{2, 1} {
			mask := cMask{}
			var context uint64 = 14695981039346656037
			continued := false
			for _, line := range h.Lines {
				if line.T != 0 && line.T != side {
					continue
				}
				code := strings.TrimSpace(mask.code(line.Text))
				if line.T != 0 {
					line.Detail.cCode, line.Detail.cContext = code, context
				}
				input := signalInput{text: code}
				directive := continued || cDirective(code)
				if directive || strings.ContainsAny(code, "{}") || input.matches(codeRules[0].pattern) || input.matches(codeRules[1].pattern) || input.matches(cRules[0].pattern) || input.matches(cRules[1].pattern) {
					for _, c := range []byte(cSpacingKey(line.Text)) {
						context = (context ^ uint64(c)) * 1099511628211
					}
					context = (context ^ 255) * 1099511628211
				}
				continued = directive && strings.HasSuffix(strings.TrimSuffix(line.Text, "\r"), "\\")
			}
		}
	}
}

// A whole replacement can just be a line wrap, which row alignment cannot
// recognize. Only suppress it when the C spacing keys and newline state agree.
func cQuietBlock(old, current []*Line) bool {
	if len(old) == 0 || len(current) == 0 {
		return false
	}
	text := func(lines []*Line) string {
		var out strings.Builder
		for _, line := range lines {
			out.WriteString(line.Text)
			if line.Detail.NoNewline {
				out.WriteByte(2)
			}
			out.WriteByte('\n')
		}
		return out.String()
	}
	return cSpacingKey(text(old)) == cSpacingKey(text(current))
}
