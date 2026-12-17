package permissions

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"
)

// Preserve symbolic references. Equivalence is local to the same template.
// Substitution maps, conditionals and deployment-time lookups cannot be
// inferred just from the string displayed in a diff.
func templateString(n node) (string, bool) {
	if text := n.text(); text != "" {
		return text, !strings.Contains(text, "${")
	}
	m := n.fields()
	if len(m) != 1 {
		return "", false
	}
	if ref := m["Ref"].text(); ref != "" {
		return "${" + ref + "}", true
	}
	if sub := m["Fn::Sub"].text(); sub != "" {
		return sub, true
	}
	attr := m["Fn::GetAtt"]
	if name := attr.text(); strings.Contains(name, ".") {
		return "${" + name + "}", true
	}
	if a := attr.list(); len(a) == 2 && a[0].text() != "" && a[1].text() != "" {
		return "${" + a[0].text() + "." + a[1].text() + "}", true
	}
	return "", false
}

type policyContext struct {
	name, identity, target, kind string
	functions                    map[string]bool
}

// Build all links before reading statements. A group can reach a user via
// either the user declaration or a separate membership resource.
type templateLinks struct {
	functions map[string]bool
	managed   map[string]bool
	members   map[string][]string
	callers   map[string][]string
	attached  map[string][]string
}

func resourceFields(res node) (string, object) {
	fields := res.fields()
	return fields["Type"].text(), fields["Properties"].fields()
}

func templatePolicies(resources object) (Snapshot, bool) {
	s := snapshot(iam)
	s.Identities = map[string]bool{}
	s.Edges = map[string]int{}
	links := templateLinks{
		functions: map[string]bool{}, managed: map[string]bool{},
		members: map[string][]string{}, callers: map[string][]string{}, attached: map[string][]string{},
	}
	for name, res := range resources {
		kind, props := resourceFields(res)
		switch kind {
		case "AWS::Lambda::Function", "AWS::Serverless::Function":
			links.functions[name] = true
			if role, ok := templateString(props["Role"]); ok && strings.HasSuffix(role, ".Arn}") {
				ref := strings.TrimSuffix(role, ".Arn}") + "}"
				links.callers[ref] = append(links.callers[ref], name)
				s.Edges["function "+name+" via role "+ref] = props["Role"].line
			}
		case "AWS::IAM::ManagedPolicy":
			links.managed[name] = true
		case "AWS::IAM::User":
			for _, group := range props["Groups"].list() {
				links.member(s, group, node{res.line, object{"Ref": node{res.line, name}}})
			}
		case "AWS::IAM::UserToGroupAddition":
			for _, user := range props["Users"].list() {
				links.member(s, props["GroupName"], user)
			}
		}
	}
	for name, res := range resources {
		kind, props := resourceFields(res)
		switch kind {
		case "AWS::Serverless::Function":
			if props["Role"].line == 0 {
				links.collect(s, name, "execution role of "+name, props["Policies"], true)
			}
		case "AWS::IAM::Role", "AWS::IAM::Group", "AWS::IAM::User":
			s.Identities[name] = true
			links.collect(s, name, links.identity(strings.TrimPrefix(kind, "AWS::IAM::"), "${"+name+"}"), props["ManagedPolicyArns"], false)
		}
	}
	for name, res := range resources {
		kind, props := resourceFields(res)
		ctx := policyContext{name: name, functions: links.functions}
		switch kind {
		case "AWS::IAM::Policy", "AWS::IAM::ManagedPolicy", "AWS::IAM::RolePolicy", "AWS::IAM::UserPolicy", "AWS::IAM::GroupPolicy":
			identities := links.attached[name]
			for _, key := range []string{"Role", "User", "Group"} {
				for _, field := range []string{key + "s", key + "Name"} {
					for _, target := range props[field].list() {
						label, ok := templateString(target)
						if !ok {
							s.Unknown["owner:"+name] = true
							continue
						}
						identities = append(identities, links.identity(key, label))
						s.Edges[name+"\x00"+strings.ToLower(key)+" "+label] = target.line
					}
				}
			}
			if s.Unknown["owner:"+name] {
				continue
			}
			ctx.identity = cmp.Or(sorted(identities), "attachment unknown")
			addPolicy(s, props["PolicyDocument"], ctx)
		case "AWS::IAM::Role", "AWS::IAM::Group", "AWS::IAM::User":
			ctx.identity = links.identity(strings.TrimPrefix(kind, "AWS::IAM::"), "${"+name+"}")
			if trust := props["AssumeRolePolicyDocument"]; trust.line != 0 {
				addPolicy(s, trust, policyContext{name: name + " trust", target: "role ${" + name + "}"})
			}
			if boundary := props["PermissionsBoundary"]; boundary.line != 0 {
				value, ok := templateString(boundary)
				if ok {
					addSpecial(s, "boundary", name, boundary.line, value)
				} else {
					s.Unknown["boundary:"+name] = true
				}
			}
			for _, policy := range props["Policies"].list() {
				fields := policy.fields()
				ctx.name = name
				if label, ok := templateString(fields["PolicyName"]); ok {
					ctx.name += "/" + label
				}
				s.Edges[ctx.name+"\x00"+strings.Split(ctx.identity, ", ")[0]] = policy.line
				addPolicy(s, fields["PolicyDocument"], ctx)
			}
		case "AWS::Serverless::Function":
			if props["Role"].line != 0 {
				continue
			}
			ctx.identity = "execution role of " + name
			for _, policy := range props["Policies"].list() {
				if policy.fields()["Statement"].line != 0 {
					addPolicy(s, policy, ctx)
				}
			}
		case "AWS::Lambda::Permission":
			if !lambdaPermission(s, props, ctx) {
				s.Unknown["owner:"+name] = true
			}
		case "AWS::KMS::Key", "AWS::KMS::ReplicaKey":
			ctx.target = "key ${" + name + "}"
			if props["KeyPolicy"].line != 0 {
				addPolicy(s, props["KeyPolicy"], ctx)
			}
		case "AWS::S3::BucketPolicy", "AWS::SNS::TopicPolicy", "AWS::SQS::QueuePolicy", "AWS::SNS::TopicInlinePolicy", "AWS::SQS::QueueInlinePolicy":
			field := resourceTargets[kind]
			var targets []string
			for _, entry := range props[field].list() {
				value, ok := templateString(entry)
				if !ok {
					s.Unknown["owner:"+name] = true
					break
				}
				targets = append(targets, value)
			}
			if s.Unknown["owner:"+name] {
				continue
			}
			ctx.target = field + " " + cmp.Or(sorted(targets), name)
			addPolicy(s, props["PolicyDocument"], ctx)
		}
	}
	if len(s.Rules) == 0 && len(s.Unknown) > 0 {
		return Snapshot{}, false
	}
	if len(s.Rules) == 0 && len(s.Identities) == 0 {
		return Snapshot{}, true
	}
	return s, true
}

var resourceTargets = map[string]string{
	"AWS::S3::BucketPolicy": "Bucket", "AWS::SNS::TopicPolicy": "Topics", "AWS::SQS::QueuePolicy": "Queues",
	"AWS::SNS::TopicInlinePolicy": "TopicArn", "AWS::SQS::QueueInlinePolicy": "Queue",
}

func addPolicy(s Snapshot, document node, ctx policyContext) {
	if !addIAM(s, document.fields()["Statement"], ctx) {
		s.Unknown["owner:"+ctx.name] = true
	}
}

func (l templateLinks) member(s Snapshot, group, user node) {
	g, ok := templateString(group)
	u, known := templateString(user)
	if !ok || !known {
		s.Unknown["membership"] = true
		return
	}
	l.members[g] = append(l.members[g], u)
	s.Edges["user "+u+" via group "+g] = max(group.line, user.line)
}

func (l templateLinks) identity(kind, name string) string {
	label := strings.ToLower(kind) + " " + name
	var linked []string
	switch kind {
	case "Group":
		for _, user := range l.members[name] {
			linked = append(linked, "user "+user+" via "+label)
		}
	case "Role":
		for _, fn := range l.callers[name] {
			linked = append(linked, "function "+fn+" via "+label)
		}
	}
	if len(linked) == 0 {
		return label
	}
	return label + ", " + sorted(linked)
}

// Separate in-template policy references from opaque external attachments
// and SAM named templates. Avoid counting local grants twice.
func (l templateLinks) collect(s Snapshot, name, identity string, refs node, sam bool) {
	var managed, templates []string
	for _, ref := range refs.list() {
		if sam && ref.fields()["Statement"].line != 0 {
			continue
		}
		if label, ok := templateString(ref); ok {
			target := strings.TrimSuffix(strings.TrimPrefix(label, "${"), "}")
			if label == "${"+target+"}" && l.managed[target] {
				l.attached[target] = append(l.attached[target], identity)
				s.Edges[target+"\x00"+strings.Split(identity, ", ")[0]] = ref.line
				continue
			}
			managed = append(managed, label)
			continue
		}
		if sam && len(ref.fields()) == 1 {
			for policy, args := range ref.fields() {
				if strings.HasSuffix(policy, "Policy") && args.fields() != nil {
					data, _ := json.Marshal(condition(args))
					templates = append(templates, policy+" "+string(data))
					continue
				}
				s.Unknown["sam:"+name] = true
			}
			continue
		}
		s.Unknown["managed:"+name] = true
	}
	if len(managed) > 0 {
		addSpecial(s, "managed", name, refs.line, sorted(managed))
	}
	if len(templates) > 0 {
		addSpecial(s, "sam", name, refs.line, sorted(templates))
	}
}

func addSpecial(s Snapshot, kind, name string, line int, value string) {
	key := kind + ":" + name
	if !s.add(key, Rule{Label: name, Value: value, Line: line, IAM: iamScope{Kind: kind, Owner: key}}) {
		s.Unknown[key] = true
	}
}

// A Lambda permission is an Allow statement restricted by its source
// properties. Keep every restriction separate for condition comparison.
func lambdaPermission(s Snapshot, props object, ctx policyContext) bool {
	who, ok := templateString(props["Principal"])
	if !ok || props["FunctionName"].line == 0 {
		return false
	}
	fields := object{
		"Effect": {value: "Allow"}, "Principal": {props["Principal"].line, who},
		"Action": props["Action"], "Resource": props["FunctionName"],
	}
	filters := object{}
	for _, guard := range []struct{ prop, op, key string }{
		{"SourceArn", "StringLike", "AWS:SourceArn"}, {"SourceAccount", "StringEquals", "AWS:SourceAccount"},
		{"PrincipalOrgID", "StringEquals", "aws:PrincipalOrgID"}, {"FunctionUrlAuthType", "StringEquals", "lambda:FunctionUrlAuthType"},
		{"InvokedViaFunctionUrl", "Bool", "lambda:InvokedViaFunctionUrl"},
	} {
		n := props[guard.prop]
		if n.line == 0 {
			continue
		}
		value, ok := templateString(n)
		if b, isBool := n.value.(bool); isBool {
			value, ok = strconv.FormatBool(b), true
		}
		if !ok {
			return false
		}
		bucket := filters[guard.op].fields()
		if bucket == nil {
			bucket = object{}
			filters[guard.op] = node{n.line, bucket}
		}
		bucket[guard.key] = node{n.line, value}
	}
	if len(filters) > 0 {
		fields["Condition"] = node{props["Action"].line, filters}
	}
	return addStatement(s, fields, ctx)
}
