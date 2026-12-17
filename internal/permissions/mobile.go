package permissions

import (
	"bytes"
	"encoding/xml"
	"io"
	"strings"
)

func readAndroid(data []byte) (Snapshot, bool) {
	s := snapshot(android)
	d := xml.NewDecoder(bytes.NewReader(data))
	root, err := firstElement(d)
	if err != nil || root.Name.Local != "manifest" {
		return Snapshot{}, false
	}
	for {
		token, err := d.Token()
		if err != nil {
			return Snapshot{}, false
		}
		if _, ok := token.(xml.EndElement); ok {
			break
		}
		item, ok := token.(xml.StartElement)
		if !ok {
			continue
		}
		tag := item.Name.Local
		if tag == "uses-permission" || tag == "uses-permission-sdk-23" {
			name, limit := "", ""
			for _, attr := range item.Attr {
				if attr.Name.Space == "http://schemas.android.com/tools" && attr.Name.Local == "node" {
					return Snapshot{}, false
				}
				if attr.Name.Space != "http://schemas.android.com/apk/res/android" {
					continue
				}
				switch attr.Name.Local {
				case "name":
					name = attr.Value
				case "maxSdkVersion":
					limit = attr.Value
				}
			}
			value := tag + " " + name
			if limit != "" {
				value += " through SDK " + limit
			}
			line, _ := d.InputPos()
			if name == "" || strings.Contains(name, "${") || !s.add(tag+":"+name, Rule{Label: name, Value: value, Line: line}) {
				return Snapshot{}, false
			}
		}
		if d.Skip() != nil {
			return Snapshot{}, false
		}
	}
	return s, finishedXML(d)
}

func firstElement(d *xml.Decoder) (xml.StartElement, error) {
	for {
		t, err := d.Token()
		if err != nil {
			return xml.StartElement{}, err
		}
		if tag, ok := t.(xml.StartElement); ok {
			return tag, nil
		}
	}
}

func finishedXML(d *xml.Decoder) bool {
	for {
		t, err := d.Token()
		if err != nil {
			return err == io.EOF
		}
		switch v := t.(type) {
		case xml.StartElement:
			return false
		case xml.CharData:
			if len(bytes.TrimSpace(v)) != 0 {
				return false
			}
		}
	}
}

func readPlist(data []byte, platform string) (Snapshot, bool) {
	s := snapshot(platform)
	d := xml.NewDecoder(bytes.NewReader(data))
	root, err := firstElement(d)
	if err != nil || root.Name.Local != "plist" {
		return Snapshot{}, false
	}
	dict, err := firstElement(d)
	if err != nil || dict.Name.Local != "dict" {
		return Snapshot{}, false
	}
	for {
		t, err := d.Token()
		if err != nil {
			return Snapshot{}, false
		}
		if _, ok := t.(xml.EndElement); ok {
			break
		}
		key, ok := t.(xml.StartElement)
		if !ok {
			continue
		}
		line, _ := d.InputPos()
		var name string
		if key.Name.Local != "key" || d.DecodeElement(&name, &key) != nil || name == "" {
			return Snapshot{}, false
		}
		item, err := firstElement(d)
		if err != nil {
			return Snapshot{}, false
		}
		if platform == privacy && (!strings.HasPrefix(name, "NS") || !strings.HasSuffix(name, "UsageDescription")) {
			if d.Skip() != nil {
				return Snapshot{}, false
			}
			continue
		}
		value, ok := plistValue(d, item)
		if !ok {
			return Snapshot{}, false
		}
		if platform == privacy {
			if item.Name.Local != "string" {
				return Snapshot{}, false
			}
			value = "usage description present"
		}
		if !s.add(name, Rule{Label: name, Value: name + " = " + value, Line: line}) {
			return Snapshot{}, false
		}
	}
	return s, finishedXML(d)
}

func plistValue(d *xml.Decoder, tag xml.StartElement) (string, bool) {
	switch tag.Name.Local {
	case "true", "false":
		return tag.Name.Local, d.Skip() == nil
	case "string", "integer":
		var value string
		if d.DecodeElement(&value, &tag) != nil {
			return "", false
		}
		return value, true
	case "array":
		var items []string
		for {
			t, err := d.Token()
			if err != nil {
				return "", false
			}
			if _, ok := t.(xml.EndElement); ok {
				return "[" + sorted(items) + "]", true
			}
			child, ok := t.(xml.StartElement)
			if !ok {
				continue
			}
			var value string
			if child.Name.Local != "string" || d.DecodeElement(&value, &child) != nil {
				return "", false
			}
			items = append(items, value)
		}
	}
	return "", false
}
