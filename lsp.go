package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
)

type lspMessage struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
}

type lspDocument struct {
	URI     string `json:"uri"`
	Version int    `json:"version"`
	Text    string `json:"text"`
}

const (
	addFieldCommand           = "go-package-on-open.add-field"
	implementInterfaceCommand = "go-package-on-open.implement-interface"
	testCommand               = "go-package-on-open.test"
	createMethodCommand       = "go-package-on-open.create-method"
	fakeCommand               = "go-package-on-open.fake"
	draftCommand              = "go-package-on-open.draft"
	errorCommand              = "go-package-on-open.error"
	structCommand             = "go-package-on-open.struct"
	navigationCommand         = "go-package-on-open.navigate"
)

var goCommands = []string{
	addFieldCommand, implementInterfaceCommand, testCommand, createMethodCommand, fakeCommand,
	draftCommand, errorCommand, structCommand, navigationCommand,
}

type clientOptions struct {
	edit            bool
	create          bool
	show            bool
	refresh         bool
	snippets        bool
	navigation      bool
	hasGopls        bool
	selection       *lspRange
	commandPosition *lspPosition
	runner          *testRunner
}

type actionTarget struct {
	URI       string      `json:"uri"`
	Version   int         `json:"version"`
	Position  lspPosition `json:"position"`
	Title     string      `json:"title"`
	Selection *lspRange   `json:"selection,omitempty"`
}

type goTextEdit struct {
	span lspRange
	text string
}

func insertText(position lspPosition, text string) goTextEdit {
	return goTextEdit{lspRange{Start: position, End: position}, text}
}

type goLocation struct {
	uri      string
	position lspPosition
}

type goAction struct {
	commandID  string
	title      string
	detail     string
	span       lspRange
	uri        string
	edits      []goTextEdit
	quickFix   bool
	create     bool
	open       *goLocation
	run        *testRun
	preview    string
	menuOnly   bool
	selection  *lspRange
	navigation *navigationQuery
}

func (action goAction) command(doc lspDocument) map[string]any {
	return map[string]any{
		"title": action.title, "command": action.commandID,
		"arguments": []actionTarget{{doc.URI, doc.Version, action.span.Start, action.title, action.selection}},
	}
}

type pendingAction struct {
	command json.RawMessage
	action  goAction
}

type pendingConfirmation struct {
	request lspMessage
	action  goAction
}

type lockedWriter struct {
	mu sync.Mutex
	io.Writer
}

func (writer *lockedWriter) Write(data []byte) (int, error) {
	writer.mu.Lock()
	defer writer.mu.Unlock()
	return writer.Writer.Write(data)
}

func serveGoPackages(input io.Reader, output io.Writer) error {
	reader := bufio.NewReader(input)
	output = &lockedWriter{Writer: output}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	menu := editorMenu{ctx: ctx, output: output, gopls: findGopls(), pending: make(map[string]func(string))}
	runner := testRunner{ctx: ctx, output: output, active: make(map[string]bool), menu: &menu}
	requestNumber := 0
	openDocs := make(map[string]lspDocument)
	pendingEdits := make(map[string]pendingAction)
	busyDocs := make(map[string]bool)
	confirmations := make(map[string]pendingConfirmation)
	options := clientOptions{hasGopls: menu.gopls != "", runner: &runner}
	queueEdit := func(id json.RawMessage, action goAction) map[string]any {
		path := fileURIPath(action.uri)
		if len(action.edits) == 0 || busyDocs[path] {
			return map[string]any{"id": id, "result": nil}
		}
		var version any
		if doc, open := openDocs[path]; open {
			version = doc.Version
		}
		requestNumber++
		edit := workspaceEdit(requestNumber, action, version)
		pendingEdits[edit["id"].(string)] = pendingAction{id, action}
		busyDocs[path] = true
		return edit
	}
	configureGoImporter()
	imports := make(workspaceImports)
	shuttingDown := false
	for {
		message, err := readLSPMessage(reader)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		var response map[string]any
		result := func(value any) map[string]any {
			return map[string]any{"id": message.ID, "result": value}
		}
		switch message.Method {
		case "initialize":
			var params struct {
				Capabilities struct {
					Workspace struct {
						ApplyEdit bool `json:"applyEdit"`
						CodeLens  struct {
							RefreshSupport bool `json:"refreshSupport"`
						} `json:"codeLens"`
						WorkspaceEdit struct {
							DocumentChanges    bool     `json:"documentChanges"`
							ResourceOperations []string `json:"resourceOperations"`
						} `json:"workspaceEdit"`
					} `json:"workspace"`
					TextDocument struct {
						Completion struct {
							CompletionItem struct {
								SnippetSupport bool `json:"snippetSupport"`
							} `json:"completionItem"`
						} `json:"completion"`
					} `json:"textDocument"`
					Window struct {
						ShowDocument struct {
							Support bool `json:"support"`
						} `json:"showDocument"`
					} `json:"window"`
				} `json:"capabilities"`
			}
			if json.Unmarshal(message.Params, &params) == nil {
				workspace := params.Capabilities.Workspace
				options.edit = workspace.ApplyEdit && workspace.WorkspaceEdit.DocumentChanges
				options.create = slices.Contains(workspace.WorkspaceEdit.ResourceOperations, "create")
				options.show = params.Capabilities.Window.ShowDocument.Support
				options.navigation = options.show
				options.snippets = params.Capabilities.TextDocument.Completion.CompletionItem.SnippetSupport
				options.refresh = workspace.CodeLens.RefreshSupport
			}
			capabilities := map[string]any{"textDocumentSync": map[string]any{"openClose": true, "change": 1}}
			if options.edit || options.show {
				capabilities["hoverProvider"] = true
				capabilities["codeLensProvider"] = map[string]any{"resolveProvider": false}
				capabilities["codeActionProvider"] = map[string]any{"codeActionKinds": []string{"quickfix"}}
				capabilities["executeCommandProvider"] = map[string]any{"commands": goCommands}
			}
			if options.snippets {
				capabilities["completionProvider"] = map[string]any{"triggerCharacters": []string{"."}}
			}
			response = result(map[string]any{"capabilities": capabilities, "serverInfo": map[string]any{"name": "Go Package on Open"}})
		case "textDocument/didOpen":
			var params struct {
				Document lspDocument `json:"textDocument"`
			}
			if json.Unmarshal(message.Params, &params) == nil {
				if path := fileURIPath(params.Document.URI); path != "" {
					openDocs[path] = params.Document
				}
			}
			if options.edit && !shuttingDown && !busyDocs[fileURIPath(params.Document.URI)] {
				requestNumber++
				response = packageEdit(params.Document, requestNumber)
			}
		case "textDocument/didChange":
			var params struct {
				Document lspDocument `json:"textDocument"`
				Changes  []struct {
					Text  string    `json:"text"`
					Range *lspRange `json:"range"`
				} `json:"contentChanges"`
			}
			if json.Unmarshal(message.Params, &params) == nil && len(params.Changes) > 0 {
				path := fileURIPath(params.Document.URI)
				change := params.Changes[len(params.Changes)-1]
				if old, ok := openDocs[path]; ok && params.Document.Version > old.Version && change.Range == nil {
					params.Document.Text = change.Text
					openDocs[path] = params.Document
				}
			}
		case "textDocument/didClose":
			var params struct {
				Document lspDocument `json:"textDocument"`
			}
			if json.Unmarshal(message.Params, &params) == nil {
				delete(openDocs, fileURIPath(params.Document.URI))
			}
		case "textDocument/codeLens", "textDocument/codeAction", "textDocument/hover":
			response = result(documentActions(message, openDocs, options, imports, shuttingDown))
		case "textDocument/completion":
			response = result(nil)
			if options.snippets && !shuttingDown {
				response = result(postfixCompletions(message, openDocs, imports))
			}
		case "workspace/executeCommand":
			response = result(nil)
			if !shuttingDown {
				if action, ok := resolveAction(message.Params, openDocs, options, imports); ok {
					switch {
					case action.run != nil:
						runner.start(*action.run, openDocs, options.refresh)
					case action.navigation != nil:
						menu.navigate(*action.navigation, openDocs)
					case len(action.edits) == 0 && action.open != nil:
						menu.open(*action.open)
					case action.preview != "":
						requestNumber++
						id := fmt.Sprintf("go-confirm-%d", requestNumber)
						confirmations[id] = pendingConfirmation{message, action}
						response = map[string]any{"id": id, "method": "window/showMessageRequest", "params": map[string]any{
							"type": 3, "message": action.title + "\n\n" + action.preview,
							"actions": []map[string]string{{"title": "Apply"}, {"title": "Cancel"}},
						}}
					default:
						response = queueEdit(message.ID, action)
					}
				}
			}
		case "shutdown":
			shuttingDown = true
			cancel()
			response = result(nil)
		case "exit":
			return nil
		default:
			var id string
			_ = json.Unmarshal(message.ID, &id)
			if pending, ok := confirmations[id]; message.Method == "" && ok {
				delete(confirmations, id)
				response = map[string]any{"id": pending.request.ID, "result": nil}
				var chosen struct {
					Title string `json:"title"`
				}
				if !shuttingDown && json.Unmarshal(message.Result, &chosen) == nil && chosen.Title == "Apply" {
					if action, ok := resolveAction(pending.request.Params, openDocs, options, imports); ok &&
						action.uri == pending.action.uri && action.create == pending.action.create && slices.Equal(action.edits, pending.action.edits) {
						response = queueEdit(pending.request.ID, action)
					}
				}
			} else if message.Method == "" && menu.handle(id, message.Result) {
				continue
			} else if pending, ok := pendingEdits[id]; message.Method == "" && ok {
				delete(pendingEdits, id)
				delete(busyDocs, fileURIPath(pending.action.uri))
				var edit struct {
					Applied bool `json:"applied"`
				}
				if !shuttingDown && json.Unmarshal(message.Result, &edit) == nil && edit.Applied {
					if pending.action.open != nil {
						requestNumber++
						if err := writeLSPMessage(output, showDocument(requestNumber, pending.action.open)); err != nil {
							return err
						}
					}
					if options.refresh {
						requestNumber++
						refresh := map[string]any{
							"id":     fmt.Sprintf("go-package-%d", requestNumber),
							"method": "workspace/codeLens/refresh",
						}
						if err := writeLSPMessage(output, refresh); err != nil {
							return err
						}
					}
				}
				response = map[string]any{"id": pending.command, "result": nil}
			} else if message.Method != "" && len(message.ID) > 0 {
				response = map[string]any{"id": message.ID, "error": map[string]any{
					"code": -32601, "message": "Method not found",
				}}
			}
		}
		if response != nil {
			if err := writeLSPMessage(output, response); err != nil {
				return err
			}
		}
	}
}

func goActions(doc lspDocument, docs map[string]lspDocument, options clientOptions, imports workspaceImports, command string) []goAction {
	path := fileURIPath(doc.URI)
	if path == "" || !strings.HasSuffix(path, ".go") {
		return nil
	}
	files := token.NewFileSet()
	active, err := parseBuffer(files, path, doc)
	if err != nil {
		return nil
	}
	var actions []goAction
	if options.show && (command == "" || command == testCommand) {
		actions = testActions(files, path, active, docs, options)
	}
	if !(options.edit || options.navigation) || command == testCommand {
		return actions
	}
	analysis := checkGoPackage(files, path, active, docs, imports)
	if analysis.pkg == nil {
		return actions
	}
	if options.navigation && (command == "" || command == navigationCommand) {
		actions = append(actions, navigationActions(analysis, options.hasGopls, options.commandPosition)...)
	}
	if options.edit {
		if command == "" || command == addFieldCommand {
			actions = append(actions, addFieldFixes(analysis, fieldCandidates(active.ast))...)
		}
		if command == "" || command == implementInterfaceCommand {
			actions = append(actions, implementInterfaces(analysis)...)
		}
		if command == "" || command == createMethodCommand {
			actions = append(actions, createMethodActions(analysis, options.show)...)
		}
		if command == "" || command == fakeCommand {
			actions = append(actions, fakeActions(analysis, docs, options)...)
		}
		if command == "" || command == draftCommand {
			actions = append(actions, draftingActions(analysis, options.show)...)
		}
		if command == "" || command == errorCommand {
			actions = append(actions, errorActions(analysis, options.show)...)
		}
		if command == "" || command == structCommand {
			actions = append(actions, structureActions(analysis, options)...)
		}
	}
	return actions
}

func documentActions(message lspMessage, documents map[string]lspDocument, options clientOptions, imports workspaceImports, shuttingDown bool) any {
	var params struct {
		Document lspDocument `json:"textDocument"`
		Range    lspRange    `json:"range"`
		Position lspPosition `json:"position"`
		Context  struct {
			Only []string `json:"only"`
		} `json:"context"`
	}
	actions := make([]map[string]any, 0)
	isHover := message.Method == "textDocument/hover"
	var empty any = actions
	if isHover {
		empty = nil
	}
	if shuttingDown || json.Unmarshal(message.Params, &params) != nil {
		return empty
	}
	if message.Method == "textDocument/codeAction" &&
		len(params.Context.Only) != 0 && !slices.Contains(params.Context.Only, "quickfix") && !slices.Contains(params.Context.Only, "") {
		return actions
	}
	doc, open := documents[fileURIPath(params.Document.URI)]
	if !open {
		return empty
	}
	if isHover {
		options.show = false
	}
	if message.Method == "textDocument/codeAction" && beforePosition(params.Range.Start, params.Range.End) {
		options.selection = &params.Range
	}
	for _, action := range goActions(doc, documents, options, imports, "") {
		switch message.Method {
		case "textDocument/codeLens":
			if !action.menuOnly {
				actions = append(actions, map[string]any{"range": action.span, "command": action.command(doc)})
			}
		case "textDocument/codeAction":
			if action.quickFix && !beforePosition(params.Range.End, action.span.Start) && !beforePosition(action.span.End, params.Range.Start) {
				actions = append(actions, map[string]any{"title": action.title, "kind": "quickfix", "command": action.command(doc)})
			}
		case "textDocument/hover":
			if !action.menuOnly && !beforePosition(params.Position, action.span.Start) && beforePosition(params.Position, action.span.End) {
				content := action.title + ". Click the action above this line."
				if action.detail != "" {
					content += "\n\n" + action.detail
				}
				return map[string]any{"range": action.span, "contents": map[string]any{"kind": "plaintext", "value": content}}
			}
		}
	}
	if isHover {
		return nil
	}
	return actions
}

func resolveAction(raw json.RawMessage, documents map[string]lspDocument, options clientOptions, imports workspaceImports) (goAction, bool) {
	var params struct {
		Command   string         `json:"command"`
		Arguments []actionTarget `json:"arguments"`
	}
	if json.Unmarshal(raw, &params) != nil || len(params.Arguments) != 1 ||
		!slices.Contains(goCommands, params.Command) {
		return goAction{}, false
	}
	target := params.Arguments[0]
	doc, ok := documents[fileURIPath(target.URI)]
	if !ok || doc.Version != target.Version {
		return goAction{}, false
	}
	options.selection, options.commandPosition = target.Selection, &target.Position
	for _, action := range goActions(doc, documents, options, imports, params.Command) {
		if action.span.Start == target.Position && action.title == target.Title {
			return action, true
		}
	}
	return goAction{}, false
}

func packageEdit(doc lspDocument, requestNumber int) map[string]any {
	if doc.Text != "" {
		return nil
	}
	path := fileURIPath(doc.URI)
	name := filepath.Base(path)
	if path == "" || !strings.HasSuffix(name, ".go") || name[0] == '.' || name[0] == '_' {
		return nil
	}
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		return nil
	}
	packageName, starter, err := packageFor(path, "")
	if err != nil {
		return nil
	}
	action := goAction{title: "Insert Go package declaration", uri: doc.URI,
		edits: []goTextEdit{insertText(lspPosition{}, goFileBody(packageName, starter))}}
	return workspaceEdit(requestNumber, action, doc.Version)
}

func workspaceEdit(requestNumber int, action goAction, version any) map[string]any {
	var changes []any
	if action.create {
		changes = append(changes, map[string]any{"kind": "create", "uri": action.uri})
	}
	var edits []any
	for _, insert := range action.edits {
		edits = append(edits, map[string]any{
			"range":   insert.span,
			"newText": insert.text,
		})
	}
	changes = append(changes, map[string]any{
		"textDocument": map[string]any{"uri": action.uri, "version": version},
		"edits":        edits,
	})
	return map[string]any{
		"id":     fmt.Sprintf("go-package-%d", requestNumber),
		"method": "workspace/applyEdit",
		"params": map[string]any{"label": action.title, "edit": map[string]any{"documentChanges": changes}},
	}
}

func showDocument(requestNumber int, location *goLocation) map[string]any {
	return map[string]any{
		"id":     fmt.Sprintf("go-package-%d", requestNumber),
		"method": "window/showDocument",
		"params": map[string]any{
			"uri": location.uri, "takeFocus": true,
			"selection": lspRange{Start: location.position, End: location.position},
		},
	}
}

func readLSPMessage(reader *bufio.Reader) (lspMessage, error) {
	var message lspMessage
	var length int
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return message, err
		}
		line = strings.TrimSpace(line)
		if line == "" {
			break
		}
		key, value, _ := strings.Cut(line, ":")
		if strings.EqualFold(key, "Content-Length") {
			length, err = strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return message, err
			}
		}
	}
	if length <= 0 || length > 32*1024*1024 {
		return message, fmt.Errorf("invalid LSP message size: %d", length)
	}
	body := make([]byte, length)
	if _, err := io.ReadFull(reader, body); err != nil {
		return message, err
	}
	err := json.Unmarshal(body, &message)
	return message, err
}

func writeLSPMessage(output io.Writer, message map[string]any) error {
	message["jsonrpc"] = "2.0"
	body, err := json.Marshal(message)
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "Content-Length: %d\r\n\r\n%s", len(body), body)
	return err
}
