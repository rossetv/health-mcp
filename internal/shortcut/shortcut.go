// Package shortcut writes the iPhone Shortcut that syncs Apple Health with the
// service, from the table of kinds.
package shortcut

import (
	"github.com/rossetv/health-mcp/internal/kinds"
)

// proofDays is how far back the newest steps reading is looked for, which shows
// that the phone let Health be read.
const proofDays = 7

// File gives the unsigned Shortcut as an XML property list. It holds no address
// or key: the person pastes those on the phone, when they add it.
func File() []byte {
	b := &builder{}

	// The import question points at the first action.
	code := b.text("")
	parts := b.act("text.split", dict{"text": attach(code), "WFTextSeparator": "Spaces"})
	part := func(n int) dict {
		return b.act("getitemfromlist", dict{"WFInput": attach(parts), "WFItemSpecifier": "Item At Index", "WFItemIndex": n})
	}
	site, id, secret := part(1), part(2), part(3)
	headers := table(str("CF-Access-Client-Id", id), str("CF-Access-Client-Secret", secret))
	post := func(id, path string, body ...field) dict {
		return b.act("downloadurl", dict{
			"UUID": id, "WFURL": text(site, "/sync/"+path), "WFHTTPMethod": "POST", "ShowHeaders": true,
			"WFHTTPHeaders": headers, "WFHTTPBodyType": "JSON", "WFJSONValues": table(body...),
		})
	}

	// iOS asks once for each action, by its id, whether it may send something, so
	// requests share one: else the person is asked again for every kind.
	next, send := b.id(), b.id()

	proof := b.newestSteps()
	// The server reads from this how the phone writes numbers.
	sample := b.number(1234.5)
	// To be raised when a branch for an entry is added: the server hands a Shortcut only what its version knows.
	start := post(b.id(), "start", integer("v", "2"), str("proof", iso(proof, "Start Date")), str("number", sample))
	// A refusal can be a page of HTML, so it is looked at as text before it is read.
	b.when(b.text(start), doesNotContain, `"run"`, func() {
		b.act("notification", dict{
			"WFNotificationActionTitle": "Not synced",
			"WFNotificationActionBody":  "Your server did not let this Shortcut in. If this goes on, open the set-up page.",
		})
		b.act("exit", dict{})
	})
	run := b.text(key(start, "run"))

	b.entries(func(body ...field) dict { return post(next, "next", body...) }, run, b.number(text(key(start, "entries"))))
	b.reads(func(body ...field) { post(send, "samples", body...) }, run, b.act("getvalueforkey", dict{"WFInput": attach(start), "WFDictionaryKey": "ask"}))

	proof = b.newestSteps()
	post(send, "end", str("run", run), str("proof", iso(proof, "Start Date")))
	// What the last action gives is what the Shortcut hands to whoever ran it, and iOS asks before it does.
	b.act("nothing", dict{})

	return plist(dict{
		"WFWorkflowMinimumClientVersion":       900,
		"WFWorkflowMinimumClientVersionString": "900",
		"WFWorkflowClientVersion":              "2600",
		"WFWorkflowIcon":                       dict{"WFWorkflowIconStartColor": 4282601983, "WFWorkflowIconGlyphNumber": 59511},
		"WFWorkflowTypes":                      []any{},
		"WFWorkflowInputContentItemClasses":    []any{},
		"WFWorkflowImportQuestions": []any{dict{
			"ActionIndex": 0, "Category": "Parameter", "ParameterKey": "WFTextActionText",
			"Text": "Paste the set-up code from your set-up page", "DefaultValue": "",
		}},
		"WFWorkflowActions":  b.actions,
		"WFWorkflowTriggers": triggers(),
	})
}

// entries logs what the server hands out, one call of next for each entry
// promised and one more to report the last.
func (b *builder) entries(post func(body ...field) dict, run, promised dict) {
	const done = "done"
	none := b.text("")
	next := func() dict { return post(str("run", run), str("done", named(done))) }

	b.set(done, none)
	b.block("repeat.count", dict{"WFRepeatCount": attach(promised)}, func() {
		entry := next()
		b.set(done, none)
		kind := b.text(key(entry, "kind"))
		for _, k := range kinds.All {
			if k.Log == "" {
				continue
			}
			name := k.Name
			if k.Pair != "" {
				name = kinds.BloodPressure
			}
			b.when(kind, is, name, func() {
				params := dict{"WFQuantitySampleType": k.Log, "WFQuantitySampleDate": text(key(entry, "at"))}
				if k.Area == kinds.Sleep {
					params["WFCategorySampleEnumeration"] = text(key(entry, "stage"))
					params["WFSampleEndDate"] = text(key(entry, "end"))
				} else {
					params["WFQuantitySampleQuantity"] = quantity(entry, "value", k.LogUnit)
				}
				if k.Pair != "" {
					params["WFQuantitySampleAdditionalQuantity"] = quantity(entry, "value2", k.LogUnit)
				}
				b.act("health.quantity.log", params)
				// Only here: an id sent as done tells the server it is in Health.
				b.set(done, b.text(key(entry, "id")))
			})
		}
	})
	next()
}

// The amount is the bare variable: wrapped as an attachment or as text it is
// logged as 0, with no error.
func quantity(entry dict, name, unit string) dict {
	return dict{
		"Value":               dict{"Magnitude": key(entry, name), "Unit": unit},
		"WFSerializationType": "WFQuantityFieldValue",
	}
}

// reads sends each kind the server asks for, in a request of its own, so that
// one that fails takes no other with it.
func (b *builder) reads(send func(body ...field), run, ask dict) {
	for _, k := range kinds.All {
		asked := b.act("getvalueforkey", dict{"WFInput": attach(ask), "WFDictionaryKey": k.Name})
		how := b.text(key(asked, "how"))
		read := func(way, group string, watches ...string) {
			b.when(how, is, way, func() {
				dates := between(key(asked, "from"), key(asked, "to"))
				var parts []field
				// The Watch comes first: if the phone locks on the way, the whole kind comes
				// empty, and not a sum with nothing to show that the Watch is in it.
				for _, watch := range watches {
					parts = append(parts, object(watch, columns(b.find(k.Find, dates, 0, "Hour", fromSource(key(asked, watch))))...))
				}
				all := b.find(k.Find, dates, 0, group)
				send(str("run", run), object("kinds", object(k.Name, append(columns(all), parts...)...)))
			})
		}
		if !k.ByHour {
			read("readings", "")
			continue
		}
		read("hours", "Hour")
		read("watch", "Hour", "watch")
		read("watches", "Hour", "watch", "watch2")
	}
}

func columns(found dict) []field {
	return []field{
		str("kind", prop(found, "Type")), str("value", prop(found, "Value")), str("unit", prop(found, "Unit")),
		str("start", iso(found, "Start Date")), str("end", iso(found, "End Date")), str("source", prop(found, "Source")),
	}
}

func (b *builder) newestSteps() dict {
	steps, _ := kinds.ByName("steps")
	return b.find(steps.Find, lastDays(proofDays), 1, "")
}

func lastDays(n int) dict {
	return dict{"Operator": 1001, "Property": "Start Date", "Removable": true, "Values": dict{"Number": n, "Unit": 16}}
}

// between takes whole days of the phone's own zone: from the one from is in up
// to the one before that of to. Shortcuts reads both out of the server's text.
func between(from, to dict) dict {
	return dict{"Operator": 1003, "Property": "Start Date", "Removable": true,
		"Values": dict{"Date": attach(from), "AnotherDate": attach(to)}}
}

// fromSource takes one source, by its whole name. One that Health does not know gives
// nothing, with no error.
func fromSource(name dict) dict {
	return dict{"Operator": is, "Property": "Source", "Removable": true, "Values": dict{
		"Enumeration": dict{"Value": text(name), "WFSerializationType": "WFStringSubstitutableState"}}}
}

// find looks up one kind over the dates of a filter row, and by what more rows
// say. A Find with no dates gives Steps, with no error.
func (b *builder) find(name string, dates dict, limit int, group string, more ...any) dict {
	rows := append([]any{
		dict{"Operator": 4, "Property": "Type", "Removable": false, "Values": dict{
			"Enumeration": dict{"Value": name, "WFSerializationType": "WFStringSubstitutableState"}}},
		dates,
	}, more...)
	params := dict{
		"WFContentItemFilter": dict{
			"Value": dict{"WFActionParameterFilterPrefix": 1, "WFContentPredicateBoundedDate": false,
				"WFActionParameterFilterTemplates": rows},
			"WFSerializationType": "WFContentPredicateTableTemplate"},
		"WFContentItemSortProperty": "Start Date",
		"WFContentItemSortOrder":    "Latest First",
	}
	if limit > 0 {
		params["WFContentItemLimitEnabled"], params["WFContentItemLimitNumber"] = true, limit
	}
	if group != "" {
		params["WFHKSampleFilteringGroupBy"], params["WFHKSampleFilteringFillMissing"] = group, false
	}
	return b.act("filter.health.quantity", params)
}
