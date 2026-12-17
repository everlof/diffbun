package permissions

import (
	"bytes"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Accept arbitrary template filenames. An ordinary config or workflow should
// not cost a YAML parse. This check also runs on individual removed lines.
func providerHint(text string) bool {
	return strings.Contains(text, "rbac.authorization.k8s.io") || strings.Contains(text, "bindings") ||
		strings.Contains(text, "roleAssignments") || strings.Contains(text, "roleassignments") ||
		strings.Contains(text, "_iam_") || strings.Contains(text, "azurerm_role_assignment")
}

func MayContainTemplate(text string) bool {
	if providerHint(text) {
		return true
	}
	return strings.Contains(text, "AWS::") || strings.Contains(text, "Resources") || strings.Contains(text, `\u`)
}

func readTemplate(data []byte) (Snapshot, bool) {
	if !MayContainTemplate(string(data)) {
		return Snapshot{}, true
	}
	if bytes.Contains(data, []byte("rbac.authorization.k8s.io")) && !bytes.Contains(data, []byte("AWS::")) {
		return readRBACStream(data)
	}
	root, ok := yamlDocument(data)
	if !ok {
		return Snapshot{}, false
	}
	resources := root["Resources"]
	if resources.line == 0 {
		return readProvider(root)
	}
	if resources.fields() == nil {
		return Snapshot{}, false
	}
	return templatePolicies(resources.fields())
}

func yamlDocument(data []byte) (object, bool) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var doc, extra yaml.Node
	if dec.Decode(&doc) != nil || len(doc.Content) != 1 || dec.Decode(&extra) != io.EOF {
		return nil, false
	}
	budget := 64000
	root, ok := templateNode(doc.Content[0], 0, &budget)
	return root.fields(), ok && root.fields() != nil
}

// Convert short tags to the same representation as long-form CloudFormation
// JSON. Keep source positions. Never dereference aliases or run transforms.
func templateNode(n *yaml.Node, depth int, budget *int) (node, bool) {
	*budget--
	if *budget < 0 || depth > 64 {
		return node{}, false
	}
	result := node{line: n.Line}
	switch n.Kind {
	case yaml.MappingNode:
		m := make(object, len(n.Content)/2)
		for i := 0; i < len(n.Content); i += 2 {
			key := n.Content[i]
			if key.Kind != yaml.ScalarNode || key.Value == "<<" || m[key.Value].line != 0 {
				return node{}, false
			}
			child, ok := templateNode(n.Content[i+1], depth+1, budget)
			if !ok {
				return node{}, false
			}
			m[key.Value] = child
		}
		result.value = m
	case yaml.SequenceNode:
		items := make([]node, len(n.Content))
		for i, element := range n.Content {
			child, ok := templateNode(element, depth+1, budget)
			if !ok {
				return node{}, false
			}
			items[i] = child
		}
		result.value = items
	case yaml.ScalarNode:
		result.value = n.Value
	default:
		return node{}, false
	}
	if strings.HasPrefix(n.Tag, "!") && !strings.HasPrefix(n.Tag, "!!") {
		name := strings.TrimPrefix(n.Tag, "!")
		if name != "Ref" {
			name = "Fn::" + name
		}
		result.value = object{name: result}
	}
	return result, true
}
