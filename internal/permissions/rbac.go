package permissions

import (
	"bytes"
	"cmp"
	"io"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Role and binding are commonly separate documents in a single manifest.
// Retain the source lines across document boundaries and never expand aliases.
func readRBACStream(data []byte) (Snapshot, bool) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	budget := 64000
	var docs []object
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if err == io.EOF {
			break
		}
		if err != nil || len(doc.Content) != 1 || len(docs) >= 512 {
			return Snapshot{}, false
		}
		n, ok := templateNode(doc.Content[0], 0, &budget)
		if !ok {
			return Snapshot{}, false
		}
		docFields := n.fields()
		if strings.HasPrefix(docFields["apiVersion"].text(), "rbac.authorization.k8s.io/") {
			docs = append(docs, docFields)
		}
	}
	if len(docs) == 0 {
		return Snapshot{}, true
	}
	return readRBAC(docs)
}

// A namespace wildcard must not consume the group or subresource.
func kubeResource(patterns []string, resource string) truth {
	parts := strings.SplitN(resource, "/", 3)
	if len(parts) != 3 {
		return unknown
	}
	for _, pattern := range patterns {
		wanted := strings.SplitN(pattern, "/", 3)
		if len(wanted) != 3 {
			return unknown
		}
		if wanted[0] != "*" && wanted[0] != parts[0] || wanted[1] != "*" && wanted[1] != parts[1] {
			continue
		}
		if wanted[2] == "*" || wanted[2] == parts[2] {
			return yes
		}
		if suffix, ok := strings.CutPrefix(wanted[2], "*/"); ok && strings.HasSuffix(parts[2], "/"+suffix) {
			return yes
		}
	}
	return no
}

// A role's rules have no names, and their order means nothing. The place in the
// key only keeps them apart: they are compared like anonymous IAM statements.
func (s Snapshot) roleRule(key, id, ns string, r node) bool {
	rule := r.fields()
	verbs, ok := stringsOf(rule["verbs"])
	resources, valid := stringsOf(rule["resources"])
	groups := rule["apiGroups"].list()
	if !ok || !valid || rule["resourceNames"].line != 0 || len(groups) == 0 || len(groups)*len(resources) > 128 {
		return false
	}
	var targets []string
	for _, group := range groups {
		g, isString := group.value.(string)
		if !isString {
			return false
		}
		for _, resource := range resources {
			targets = append(targets, cmp.Or(g, "core")+"/"+resource)
		}
	}
	s.assignment(key, id, r.line, Assignment{Kind: "rules", Role: id, Namespace: ns, Operations: verbs, Resources: targets})
	read, ok := s.Rules[key]
	if !ok {
		return false
	}
	read.IAM = iamScope{Owner: id, Actions: strings.Join(read.Grant.Operations, ", ")}
	for _, target := range read.Grant.Resources {
		read.IAM.Resources = append(read.IAM.Resources, iamResource{Pattern: target, Line: r.line})
	}
	s.Rules[key] = read
	return true
}

func readRBAC(docs []object) (Snapshot, bool) {
	s := snapshot(kubernetes)
	for _, f := range docs {
		kind, meta := f["kind"].text(), f["metadata"].fields()
		name := meta["name"].text()
		ns := cmp.Or(meta["namespace"].text(), "default")
		if strings.HasPrefix(kind, "Cluster") {
			ns = "*"
		}
		id := kind + " " + ns + "/" + name
		if name == "" || f["aggregationRule"].line != 0 {
			s.Unknown["owner:"+id] = true
			continue
		}
		switch kind {
		case "Role", "ClusterRole":
			for i, r := range f["rules"].list() {
				if !s.roleRule("anonymous:"+id+" #"+strconv.Itoa(i+1), id, ns, r) {
					s.opaque(id, r)
				}
			}
		case "RoleBinding", "ClusterRoleBinding":
			ref := f["roleRef"].fields()
			rk, rn := ref["kind"].text(), ref["name"].text()
			if rn == "" || rk != "Role" && rk != "ClusterRole" || kind == "ClusterRoleBinding" && rk != "ClusterRole" || ref["apiGroup"].text() != "rbac.authorization.k8s.io" {
				s.Unknown[id] = true
				continue
			}
			roleNS := ns
			if rk == "ClusterRole" {
				roleNS = "*"
			}
			var subjects []string
			for _, entry := range f["subjects"].list() {
				m := entry.fields()
				who, user := m["kind"].text(), m["name"].text()
				if user == "" || who != "ServiceAccount" && who != "User" && who != "Group" {
					s.Unknown[id] = true
					continue
				}
				if who == "ServiceAccount" {
					domain := cmp.Or(m["namespace"].text(), ns)
					if domain == "*" {
						s.Unknown[id] = true
						continue
					}
					user = domain + "/" + user
				}
				subjects = append(subjects, who+" "+user)
			}
			if len(subjects) > 0 {
				s.assignment(id, id, f["subjects"].line, Assignment{Kind: "binding", Role: rk + " " + roleNS + "/" + rn, Namespace: ns, Subjects: subjects})
			}
		default:
			s.Unknown[id] = true
		}
	}
	return s, true
}
