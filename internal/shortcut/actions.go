package shortcut

import (
	"fmt"
	"maps"
	"unicode/utf8"
)

// The codes Shortcuts has for the comparison of an If.
const (
	is             = 4
	doesNotContain = 999
)

type builder struct {
	actions []any
	ids     int
}

func (b *builder) id() string {
	b.ids++
	return fmt.Sprintf("00000000-0000-4000-8000-%012X", b.ids)
}

// act adds an action and gives the reference to what comes out of it.
func (b *builder) act(name string, params dict) dict {
	uuid, given := params["UUID"].(string)
	if !given {
		uuid = b.id()
		params["UUID"] = uuid
	}
	b.actions = append(b.actions, dict{
		"WFWorkflowActionIdentifier": "is.workflow.actions." + name,
		"WFWorkflowActionParameters": params,
	})
	return dict{"Type": "ActionOutput", "OutputUUID": uuid, "OutputName": name}
}

// block wraps what body adds in a flow action: If or Repeat.
func (b *builder) block(name string, params dict, body func()) {
	group := b.id()
	params["GroupingIdentifier"], params["WFControlFlowMode"] = group, 0
	b.act(name, params)
	body()
	b.act(name, dict{"GroupingIdentifier": group, "WFControlFlowMode": 2})
}

// when runs body if the output of a Text action compares so: an If on anything
// else has nothing to compare.
func (b *builder) when(plain dict, condition int, with string, body func()) {
	b.block("conditional", dict{
		"WFCondition": condition, "WFConditionalActionString": with,
		"WFInput": dict{"Type": "Variable", "Variable": attach(plain)},
	}, body)
}

func (b *builder) text(parts ...any) dict {
	return b.act("gettext", dict{"WFTextActionText": text(parts...)})
}

func (b *builder) number(from any) dict {
	return b.act("number", dict{"WFNumberActionNumber": from})
}

func (b *builder) set(variable string, from dict) {
	b.act("setvariable", dict{"WFVariableName": variable, "WFInput": attach(from)})
}

func named(variable string) dict {
	return dict{"Type": "Variable", "VariableName": variable}
}

func aggrandize(ref dict, steps ...any) dict {
	out := maps.Clone(ref)
	out["Aggrandizements"] = steps
	return out
}

func property(name string) dict {
	return dict{"Type": "WFPropertyVariableAggrandizement", "PropertyName": name}
}

func prop(ref dict, name string) dict { return aggrandize(ref, property(name)) }

func iso(ref dict, name string) dict {
	return aggrandize(ref, property(name), dict{
		"Type": "WFDateFormatVariableAggrandizement", "WFDateFormatStyle": "ISO 8601",
		"WFISO8601IncludeTime": true,
	})
}

func key(ref dict, name string) dict {
	return aggrandize(ref,
		dict{"Type": "WFCoercionVariableAggrandizement", "CoercionItemClass": "WFDictionaryContentItem"},
		dict{"Type": "WFDictionaryValueVariableAggrandizement", "DictionaryKey": name})
}

// text is a string with variables in it: each part is one or the other.
func text(parts ...any) dict {
	s, at := "", dict{}
	for _, p := range parts {
		if literal, ok := p.(string); ok {
			s += literal
			continue
		}
		at[fmt.Sprintf("{%d, 1}", utf8.RuneCountInString(s))] = p
		s += "\uFFFC"
	}
	return dict{"Value": dict{"string": s, "attachmentsByRange": at}, "WFSerializationType": "WFTextTokenString"}
}

func attach(ref dict) dict {
	return dict{"Value": ref, "WFSerializationType": "WFTextTokenAttachment"}
}

// field is one line of a dictionary in a request's headers or body.
type field struct {
	name  string
	kind  int
	value any
}

func str(name string, parts ...any) field { return field{name, 0, text(parts...)} }

func object(name string, fields ...field) field {
	return field{name, 1, dict{"Value": table(fields...), "WFSerializationType": "WFDictionaryFieldValue"}}
}

func integer(name, digits string) field { return field{name, 3, text(digits)} }

func table(fields ...field) dict {
	items := []any{}
	for _, f := range fields {
		items = append(items, dict{"WFItemType": f.kind, "WFKey": text(f.name), "WFValue": f.value})
	}
	return dict{"Value": dict{"WFDictionaryFieldValueItems": items}, "WFSerializationType": "WFDictionaryFieldValue"}
}
