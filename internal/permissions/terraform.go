package permissions

import (
	"bytes"
	"strconv"
	"strings"
	"text/scanner"
)

// Literal resource assignments only. Do not initialize a Terraform/OpenTofu
// workspace, load modules, interpolate strings or execute provider code.
var resourceAssignments = map[string][3]string{
	"aws_iam_role_policy_attachment":   {"role", "policy_arn", ""},
	"aws_iam_user_policy_attachment":   {"user", "policy_arn", ""},
	"aws_iam_group_policy_attachment":  {"group", "policy_arn", ""},
	"google_project_iam_member":        {"member", "role", "project"},
	"google_project_iam_binding":       {"members", "role", "project"},
	"google_storage_bucket_iam_member": {"member", "role", "bucket"},
	"azurerm_role_assignment":          {"principal_id", "role_definition_name", "scope"},
}

func (s Snapshot) resourceAssignment(kind, name string, fields object, line int) {
	keys, ok := resourceAssignments[kind]
	if !ok {
		return
	}
	key := kind + "." + name
	subjects, valid := stringsOf(fields[keys[0]])
	role := fields[keys[1]].text()
	if kind == "azurerm_role_assignment" && role == "" {
		role = fields["role_definition_id"].text()
	}
	scope := fields[keys[2]].text()
	if !valid || role == "" || keys[2] != "" && scope == "" || fields["condition"].line != 0 || fields["count"].line != 0 || fields["for_each"].line != 0 || strings.Contains(strings.Join(subjects, "")+role+scope, "${") {
		s.Unknown[key] = true
		return
	}
	g := Assignment{Subjects: subjects, Role: role, Kind: "role"}
	if scope != "" {
		g.Resources = []string{scope}
	}
	s.assignment(key, key, line, g)
}

func terraformJSON(resources object) (Snapshot, bool) {
	s := snapshot(infrastructure)
	for kind, names := range resources {
		for name, n := range names.fields() {
			s.resourceAssignment(kind, name, n.fields(), n.line)
		}
	}
	if len(s.Rules)+len(s.Unknown) == 0 {
		return Snapshot{}, true
	}
	return s, true
}

func MayContainTerraform(text string) bool {
	return strings.Contains(text, "_iam_") || strings.Contains(text, "role_assignment")
}

func readTerraform(data []byte) (Snapshot, bool) {
	if !bytes.Contains(data, []byte("resource")) || !MayContainTerraform(string(data)) {
		return Snapshot{}, true
	}
	// Heredoc contents may themselves contain resource-like strings.
	if bytes.Contains(data, []byte("<<")) {
		return Snapshot{}, false
	}
	var scan scanner.Scanner
	scan.Init(bytes.NewReader(data))
	scan.Mode = scanner.ScanStrings | scanner.ScanIdents | scanner.ScanComments | scanner.SkipComments
	scan.Error = func(*scanner.Scanner, string) {}
	scan.Whitespace ^= 1 << '\n'
	var words []token
	for ch := scan.Scan(); ch != scanner.EOF; ch = scan.Scan() {
		if len(words) >= 64000 {
			return Snapshot{}, false
		}
		if ch == '#' {
			for scan.Peek() != scanner.EOF && scan.Peek() != '\n' {
				scan.Next()
			}
			continue
		}
		words = append(words, token{scan.TokenText(), scan.Line})
	}
	if scan.ErrorCount > 0 {
		return Snapshot{}, false
	}
	s := snapshot(infrastructure)
	for i := 0; i < len(words); i++ {
		if words[i].text == "{" {
			_, end, ok := enclosed(words, i, "{", "}")
			if !ok {
				return Snapshot{}, false
			}
			i = end
			continue
		}
		if words[i].text != "resource" || i+3 >= len(words) || words[i+3].text != "{" {
			continue
		}
		kind, _ := strconv.Unquote(words[i+1].text)
		name, _ := strconv.Unquote(words[i+2].text)
		block, end, ok := enclosed(words, i+3, "{", "}")
		if !ok {
			return Snapshot{}, false
		}
		if _, supported := resourceAssignments[kind]; supported {
			fields, ok := literalAttributes(block)
			if ok && name != "" {
				s.resourceAssignment(kind, name, fields, words[i].line)
			} else {
				s.Unknown[kind+"."+name] = true
			}
		} else if strings.Contains(kind, "_iam_") || strings.Contains(kind, "role_assignment") {
			s.Unknown[kind+"."+name] = true
		}
		i = end
	}
	if len(s.Rules)+len(s.Unknown) == 0 {
		return Snapshot{}, true
	}
	return s, true
}

func literalAttributes(words []token) (object, bool) {
	fields := object{}
	for i := 0; i < len(words); {
		if words[i].text == "\n" {
			i++
			continue
		}
		key := words[i]
		if i+2 >= len(words) || words[i+1].text != "=" || fields[key.text].line != 0 {
			return nil, false
		}
		i += 2
		value := words[i]
		if value.text == "[" {
			items, end, ok := enclosed(words, i, "[", "]")
			if !ok {
				return nil, false
			}
			var list []node
			for _, w := range items {
				if w.text == "," || w.text == "\n" {
					continue
				}
				str, err := strconv.Unquote(w.text)
				if err != nil {
					return nil, false
				}
				list = append(list, node{w.line, str})
			}
			fields[key.text] = node{key.line, list}
			i = end + 1
		} else {
			str, err := strconv.Unquote(value.text)
			if err != nil {
				return nil, false
			}
			fields[key.text] = node{key.line, str}
			i++
		}
		if i < len(words) && words[i].text != "\n" {
			return nil, false
		}
	}
	return fields, true
}
