package app

import (
	"fmt"
	"sort"
	"strings"
)

// toolSupport says whether a model takes native tools. The order is the
// listing order.
type toolSupport int

const (
	toolsYes toolSupport = iota
	toolsUnknown
	toolsNo
)

// inputCostWeight is how many input tokens are assumed per output token when
// ranking by price: an agent mostly re-sends context.
const inputCostWeight = 3

// modelRow is one model in /models and the /model picker.
type modelRow struct {
	// ID is the model id sent to the provider.
	ID string
	// Tools is native tool support.
	Tools toolSupport
	// Context is the window in tokens (0 = unknown).
	Context int
	// Input and Output are USD per million tokens, valid when Priced.
	Input, Output float64
	// Priced reports whether the catalog has a price.
	Priced bool
	// Approx marks metadata borrowed from another provider's entry for the
	// same model, so its price and tool flag may differ here.
	Approx bool
}

// modelRows looks up metadata for ids served by the named provider.
func (a *App) modelRows(name string, ids []string) []modelRow {
	key, local := name, false
	if spec, _, err := a.resolveSpec(name); err == nil {
		key, local = spec.CatalogKey(), spec.Local
	}
	cat := a.catalogData()
	own, _ := cat.Provider(key)
	rows := make([]modelRow, 0, len(ids))
	for _, id := range ids {
		r := modelRow{ID: id, Tools: toolsUnknown}
		if m, ok := cat.Lookup(key, id); ok {
			exact := false
			if own != nil {
				_, exact = own.Models[id]
			}
			r.Approx = !exact
			r.Context = m.Context
			r.Tools = toolsNo
			if m.ToolCall {
				r.Tools = toolsYes
			}
			// Another provider's price means nothing for a local server.
			if m.Cost.Input > 0 || m.Cost.Output > 0 {
				r.Priced = !local || exact
				r.Input, r.Output = m.Cost.Input, m.Cost.Output
			}
		}
		a.mu.Lock()
		if a.noNativeTools[name+"/"+id] {
			r.Tools = toolsNo // the server said so
		}
		a.mu.Unlock()
		rows = append(rows, r)
	}
	return rows
}

// sortModelRows orders rows by tool support, then price (unpriced last), then
// id.
func sortModelRows(rows []modelRow) {
	price := func(r modelRow) float64 { return inputCostWeight*r.Input + r.Output }
	sort.SliceStable(rows, func(i, j int) bool {
		x, y := rows[i], rows[j]
		switch {
		case x.Tools != y.Tools:
			return x.Tools < y.Tools
		case x.Priced != y.Priced:
			return x.Priced
		case x.Priced && price(x) != price(y):
			return price(x) < price(y)
		}
		return x.ID < y.ID
	})
}

// detail renders a row's metadata: tool support, context and price, with "~"
// when it comes from another provider's entry.
func (r modelRow) detail() string {
	parts := []string{[...]string{toolsYes: "tools", toolsUnknown: "tools ?", toolsNo: "no tools"}[r.Tools]}
	if r.Context > 0 {
		parts = append(parts, "ctx "+kTokens(r.Context))
	}
	if r.Priced {
		parts = append(parts, fmt.Sprintf("$%.2f/$%.2f per M", r.Input, r.Output))
	}
	out := strings.Join(parts, " · ")
	if r.Approx {
		out = "~ " + out
	}
	return out
}

// modelQuery is a parsed /models argument list.
type modelQuery struct {
	// Filter is a lowercase substring of the id ("" = all).
	Filter string
	// ToolsOnly hides models known not to take native tools.
	ToolsOnly bool
	// ByName sorts alphabetically instead of by tools and price.
	ByName bool
}

// parseModelQuery reads "tools", "name" and a text filter, in any order.
func parseModelQuery(args []string) modelQuery {
	var q modelQuery
	var words []string
	for _, w := range args {
		switch w = strings.ToLower(w); w {
		case "tools":
			q.ToolsOnly = true
		case "name":
			q.ByName = true
		default:
			words = append(words, w)
		}
	}
	q.Filter = strings.Join(words, " ")
	return q
}

// apply filters and orders rows.
func (q modelQuery) apply(rows []modelRow) []modelRow {
	out := make([]modelRow, 0, len(rows))
	for _, r := range rows {
		if q.ToolsOnly && r.Tools == toolsNo || !strings.Contains(strings.ToLower(r.ID), q.Filter) {
			continue
		}
		out = append(out, r)
	}
	if q.ByName {
		sort.SliceStable(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	} else {
		sortModelRows(out)
	}
	return out
}

// describe summarizes the filters and order for the list header.
func (q modelQuery) describe() string {
	s := ""
	if q.Filter != "" {
		s += fmt.Sprintf(" matching %q", q.Filter)
	}
	if q.ToolsOnly {
		s += ", without no-tools models"
	}
	if q.ByName {
		return s + ", by name"
	}
	return s + ", tools first then cheapest"
}
