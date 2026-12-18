package main

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
)

// Import only a named, fixed-path, public GET. Never fetch external references,
// silently weaken a security requirement, or expose every operation in a spec.
func importOpenAPI(data []byte, name, id string) ([]byte, error) {
	doc, err := openapi3.NewLoader().LoadFromData(data)
	if err != nil || doc.Paths == nil || !strings.HasPrefix(doc.OpenAPI, "3.") || len(doc.Servers) != 1 || doc.Servers[0] == nil || !ident.MatchString(name) || strings.HasSuffix(name, "_") || !ident.MatchString(id) {
		return nil, errors.New("expected local OpenAPI 3 with one server, a plugin name and an operation ID")
	}
	base := strings.TrimRight(doc.Servers[0].URL, "/")
	if endpoint(base) != nil || strings.ContainsAny(base, "{}") {
		return nil, errors.New("expected fixed server URL")
	}
	var result *Plugin
	for path, item := range doc.Paths.Map() {
		if item == nil || item.Get == nil || item.Get.OperationID != id {
			continue
		}
		g := item.Get
		if result != nil || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "{}?#") || len(item.Servers) > 0 || g.Servers != nil || g.RequestBody != nil ||
			g.Security == nil && len(doc.Security) > 0 || g.Security != nil && len(*g.Security) > 0 {
			return nil, errors.New("expected one public GET with fixed path and no body")
		}
		props := map[string]any{}
		required := []string{}
		for _, ref := range append(item.Parameters, g.Parameters...) {
			if ref == nil || ref.Value == nil {
				return nil, errors.New("invalid parameter")
			}
			p := ref.Value
			if p.In == "header" && !p.Required {
				continue
			}
			if p.In != "query" || p.Schema == nil || p.Schema.Value == nil || props[p.Name] != nil || p.AllowReserved || p.Style != "" && p.Style != "form" {
				return nil, errors.New("only simple query parameters supported")
			}
			b, e := json.Marshal(p.Schema.Value)
			var prop map[string]any
			if e != nil || json.Unmarshal(b, &prop) != nil {
				return nil, errors.New("invalid parameter schema")
			}
			for k := range prop {
				switch k {
				case "type", "title", "description", "default", "enum", "minimum", "maximum", "minLength", "maxLength", "pattern", "multipleOf", "format":
				default:
					return nil, errors.New("unsupported query schema keyword")
				}
			}
			if p.Description != "" {
				prop["description"] = p.Description
			}
			props[p.Name] = prop
			if p.Required {
				required = append(required, p.Name)
			}
		}
		d := Definition{Name: id, Description: g.Summary, Get: base + path, Input: map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}}
		if d.Description == "" {
			d.Description = "GET " + path
		}
		if _, e := d.compile(name); e != nil {
			return nil, e
		}
		result = &Plugin{Name: name, Tools: []Definition{d}}
	}
	if result == nil {
		return nil, errors.New("GET operation not found")
	}
	return dumpYAML(result)
}
