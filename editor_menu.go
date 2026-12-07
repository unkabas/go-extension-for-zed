package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"sync"
)

type editorMenu struct {
	ctx     context.Context
	output  io.Writer
	gopls   string
	mu      sync.Mutex
	serial  int
	pending map[string]func(string)
}

func (menu *editorMenu) prompt(message string, actions []string, selected func(string)) {
	if menu.ctx.Err() != nil {
		return
	}
	menu.mu.Lock()
	menu.serial++
	id := fmt.Sprintf("go-menu-%d", menu.serial)
	menu.pending[id] = selected
	menu.mu.Unlock()
	items := make([]map[string]string, 0, len(actions))
	for _, title := range actions {
		items = append(items, map[string]string{"title": title})
	}
	if writeLSPMessage(menu.output, map[string]any{
		"id": id, "method": "window/showMessageRequest",
		"params": map[string]any{"type": 3, "message": message, "actions": items},
	}) != nil {
		menu.mu.Lock()
		delete(menu.pending, id)
		menu.mu.Unlock()
	}
}

func (menu *editorMenu) handle(id string, data json.RawMessage) bool {
	menu.mu.Lock()
	callback := menu.pending[id]
	delete(menu.pending, id)
	menu.mu.Unlock()
	if callback == nil {
		return false
	}
	var action struct {
		Title string `json:"title"`
	}
	if menu.ctx.Err() == nil && json.Unmarshal(data, &action) == nil {
		callback(action.Title)
	}
	return true
}

func (menu *editorMenu) refreshLenses() {
	if menu.ctx.Err() == nil {
		menu.mu.Lock()
		menu.serial++
		id := fmt.Sprintf("go-menu-refresh-%d", menu.serial)
		menu.mu.Unlock()
		_ = writeLSPMessage(menu.output, map[string]any{"id": id, "method": "workspace/codeLens/refresh"})
	}
}

func (menu *editorMenu) open(location goLocation) {
	if menu.ctx.Err() != nil {
		return
	}
	menu.mu.Lock()
	menu.serial++
	id := fmt.Sprintf("go-menu-open-%d", menu.serial)
	menu.mu.Unlock()
	msg := showDocument(0, &location)
	msg["id"] = id
	_ = writeLSPMessage(menu.output, msg)
}

func (menu *editorMenu) navigate(query navigationQuery, buffers map[string]lspDocument) {
	snapshot := maps.Clone(buffers)
	go func() {
		results := query.fallback
		if menu.gopls != "" {
			if found, ok := queryNavigation(menu.ctx, menu.gopls, query, snapshot); ok {
				results = orderedLocations(append(found, results...))
			}
		}
		if menu.ctx.Err() != nil {
			return
		}
		switch len(results) {
		case 0:
			_ = writeLSPMessage(menu.output, map[string]any{"method": "window/showMessage",
				"params": map[string]any{"type": 3, "message": "No locations found for " + query.name + "."}})
		case 1:
			menu.open(results[0].goLocation)
		default:
			menu.page(query.name, navigationRoot(fileURIPath(query.source.uri)), results, 0)
		}
	}()
}

func (menu *editorMenu) page(name, root string, results []namedLocation, start int) {
	const pageSize = 4
	end := min(start+pageSize, len(results))
	actions := make([]string, 0, pageSize+3)
	locations := make(map[string]goLocation)
	for i, result := range results[start:end] {
		title := fmt.Sprintf("%d. %s", start+i+1, locationTitle(result, root))
		actions = append(actions, title)
		locations[title] = result.goLocation
	}
	if start > 0 {
		actions = append(actions, "Previous")
	}
	if end < len(results) {
		actions = append(actions, "More")
	}
	actions = append(actions, "Cancel")
	menu.prompt(fmt.Sprintf("%s · %d locations", name, len(results)), actions, func(title string) {
		switch title {
		case "Previous":
			menu.page(name, root, results, start-pageSize)
		case "More":
			menu.page(name, root, results, end)
		default:
			if loc, ok := locations[title]; ok {
				menu.open(loc)
			}
		}
	})
}
