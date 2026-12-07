"""Exercise the language server through its stdio protocol."""

import atexit
import json
import os
import re
from pathlib import Path
import subprocess
import tempfile
from urllib.parse import unquote, urlsplit

with tempfile.TemporaryDirectory() as work:
    root = Path(work)
    service = root / 'service.go'
    impl = root / 'postgres.go'
    test = root / 'service_test.go'
    empty = root / 'new.go'
    fake = root / 'fake_Repository_service_test.go'
    service.write_text('''package repo

import (
    "context"
    "example.com/repo/contract"
)

var _ contract.Codec = &Codec{}

type Repository interface {
    Load(context.Context, ...string) ([]string, error)
    Save(string) error
}

func New() Repository {
    return &Postgres{}
}

func Bad() Repository { return &Wrong{} }

func Find(repo *Postgres, ctx context.Context, id string) (User, error) {
    user, err := repo.Find(ctx, id)
    return user, err
}

func Unknown(repo *Postgres) {
    item := repo.Unknown(nil)
    _ = item
}

func MakeUser() User {
    return User{Email: "go@example.invalid"}
}
''')
    impl.write_text('''package repo

type Postgres struct{}
type Codec struct{}
type Wrong struct{}
type User struct{}

func (*Postgres) Save(string) error { return nil }
func (*Wrong) Load(int) {}
''')
    (root / 'go.mod').write_text('module example.com/repo\n\ngo 1.25.0\n')
    empty.touch()
    contract = root / 'contract'
    contract.mkdir()
    (contract / 'codec.go').write_text("""package contract

type Data struct{}
type Codec interface {
    Encode(Data) []byte
}
""")

    binary = os.environ.get('ZED_GO_BINARY')
    if not binary:
        binary = root / 'zed-go'
        subprocess.run(['go', 'build', '-trimpath', '-o', binary, '.'],
                       cwd=Path(__file__).resolve().parents[1], check=True)
    cache = root / 'gopls-cache'
    cache.mkdir()
    env = dict(os.environ, ZED_GO_GOPLS=os.environ.get('ZED_GO_GOPLS') or 'off', GOPLSCACHE=str(cache))
    p = subprocess.Popen([binary, 'lsp'], stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=env)
    atexit.register(p.kill)
    counter = 0
    refresh_count = 0

    def send(message, **kwargs):
        data = json.dumps(dict(message, jsonrpc='2.0', **kwargs)).encode()
        p.stdin.write(f'Content-Length: {len(data)}\r\n\r\n'.encode() + data)
        p.stdin.flush()

    def read_message():
        headers = {}
        for line in iter(p.stdout.readline, b'\r\n'):
            key, _, val = line.decode().partition(':')
            if not key:
                raise RuntimeError('EOF')
            headers[key.lower()] = int(val)
        return json.loads(p.stdout.read(headers['content-length']))

    def recv():
        global refresh_count
        while True:
            message = read_message()
            if message.get('method') != 'workspace/codeLens/refresh':
                return message
            refresh_count += 1
            send(dict(id=message['id'], result=None))

    def request(method, params=None):
        global counter
        counter += 1
        send(dict(id=counter, method=method, params=params or {}))
        return counter

    def result(method, params=None):
        ident = request(method, params)
        reply = recv()
        assert reply['id'] == ident, reply
        return reply['result']

    def open_file(path, version=1):
        send(dict(method='textDocument/didOpen', params={'textDocument': {
            'uri': path.as_uri(), 'languageId': 'go', 'text': path.read_text(), 'version': version}}))

    def changed(path, version, text=None):
        send(dict(method='textDocument/didChange', params={'textDocument': {
            'uri': path.as_uri(), 'version': version}, 'contentChanges': [{'text': path.read_text() if text is None else text}]}))

    def positions(text, position):
        lines = text.splitlines(keepends=True)
        line, character = position['line'], position['character']
        return sum(map(len, lines[:line])) + character

    def apply_edit(message):
        assert message['method'] == 'workspace/applyEdit', message
        for change in message['params']['edit']['documentChanges']:
            uri = change.get('uri') or change['textDocument']['uri']
            path = Path(unquote(urlsplit(uri).path))
            if change.get('kind') == 'create':
                path.touch(exist_ok=False)
                # The editor may open the just-created, empty document before applying text.
                open_file(path)
                continue
            text = path.read_text()
            edits = []
            for edit in change['edits']:
                start, end = [positions(text, edit['range'][key]) for key in ('start', 'end')]
                edits.append((start, end, edit['newText']))
            for start, end, replacement in sorted(edits, reverse=True):
                text = text[:start] + replacement + text[end:]
            path.write_text(text)
        send(dict(id=message['id'], result={'applied': True}))

    def lenses(path):
        return {lens['command']['title']: lens['command'] for lens in result('textDocument/codeLens', {'textDocument': {'uri': path.as_uri()}})}

    def match(path, starts):
        available = lenses(path)
        items = [command for title, command in available.items() if title.startswith(starts)]
        assert len(items) == 1, list(available)
        return items[0]

    def click(command):
        return request('workspace/executeCommand', command)

    init = result('initialize', {'capabilities': {'workspace': {
        'applyEdit': True, 'codeLens': {'refreshSupport': True},
        'workspaceEdit': {'documentChanges': True, 'resourceOperations': ['create']}},
        'window': {'showDocument': {'support': True}},
        'textDocument': {'completion': {'completionItem': {'snippetSupport': True}}}}})
    assert init['capabilities']['codeLensProvider'], init
    open_file(service)
    open_file(impl, 7)
    before = impl.read_text()
    interface = match(service, 'Implement Repository on *Postgres')
    assert all('on *Wrong' not in title for title in lenses(service))
    hover = result('textDocument/hover', {'textDocument': {'uri': service.as_uri()},
        'position': interface['arguments'][0]['position']})
    assert 'Load(context.Context, ...string)' in hover['contents']['value'], hover
    assert impl.read_text() == before and not test.exists()
    command_id = click(interface)
    msg = recv()
    assert msg['params']['edit']['documentChanges'][0]['textDocument']['version'] == 7
    apply_edit(msg)
    assert recv()['id'] == command_id
    changed(impl, 8)
    assert impl.read_text().count(' Save(') == 1 and 'import "context"' in impl.read_text()
    assert interface['title'] not in lenses(service)

    command_id = click(match(service, 'Implement contract.Codec on *Codec'))
    apply_edit(recv())
    assert recv()['id'] == command_id
    changed(impl, 9)
    assert 'Encode(contract.Data)' in impl.read_text()

    add_field = match(service, 'Add Email string')
    command_id = click(add_field)
    apply_edit(recv())
    assert recv()['id'] == command_id
    changed(impl, 10)
    assert 'Email string' in impl.read_text()

    method = match(service, 'Create Find on Postgres')
    assert all('Create Unknown on' not in title for title in lenses(service))
    hover = result('textDocument/hover', {'textDocument': {'uri': service.as_uri()},
        'position': method['arguments'][0]['position']})
    assert 'Find(ctx context.Context, id string) (User, error)' in hover['contents']['value'], hover
    command_id = click(method)
    apply_edit(recv())
    show = recv()
    assert show['method'] == 'window/showDocument' and show['params']['uri'] == impl.as_uri(), show
    assert 'TODO: implement Find' in impl.read_text().splitlines()[show['params']['selection']['start']['line']]
    assert recv()['id'] == command_id
    changed(impl, 11)
    assert 'func (recv *Postgres) Find(ctx context.Context, id string) (User, error)' in impl.read_text()
    assert method['title'] not in lenses(service)

    ident = click(match(service, 'Generate fake for Repository'))
    apply_edit(recv())
    show = recv()
    assert show['method'] == 'window/showDocument' and show['params']['uri'] == fake.as_uri(), show
    assert 'type fakeRepository' in fake.read_text().splitlines()[show['params']['selection']['start']['line']]
    assert recv()['id'] == ident
    changed(fake, 2)
    ident = click(match(service, 'Open fake fakeRepository'))
    assert recv()['params']['uri'] == fake.as_uri()
    assert recv()['id'] == ident

    create = match(service, 'Create test TestNew')
    ident = click(create)
    rejected = recv()
    send(dict(id=rejected['id'], result={'applied': False}))
    assert recv()['id'] == ident and not test.exists()
    ident = click(create)
    apply_edit(recv())
    show = recv()
    assert show['method'] == 'window/showDocument' and show['params']['uri'] == test.as_uri(), show
    assert 't.Skip' in test.read_text().splitlines()[show['params']['selection']['start']['line']]
    assert recv()['id'] == ident
    changed(test, 2)
    open_test = match(service, 'Open test TestNew')
    ident = click(open_test)
    assert recv()['params']['uri'] == test.as_uri()
    assert recv()['id'] == ident

    match_source = match(test, 'Open source for TestNew')
    ident = click(match_source)
    assert recv()['params']['uri'] == service.as_uri()
    assert recv()['id'] == ident

    ident = click(match(service, 'Create test TestMakeUser'))
    apply_edit(recv())
    assert recv()['params']['uri'] == test.as_uri()
    assert recv()['id'] == ident
    changed(test, 3)
    assert test.read_text().count('import "testing"') == 1

    # The negative fixtures are intentionally invalid. Update the source overlay only,
    # leaving a compile error on disk to exercise the test runner's overlay.
    valid_source = service.read_text().replace('func Bad() Repository { return &Wrong{} }\n', '').replace(
        'func Unknown(repo *Postgres) {\n    item := repo.Unknown(nil)\n    _ = item\n}\n', '')
    changed(service, 4, valid_source)
    ident = click(create)
    assert recv() == {'id': ident, 'jsonrpc': '2.0', 'result': None}

    open_file(empty)
    apply_edit(recv())
    assert empty.read_text() == 'package repo\n\n'
    changed(empty, 2)

    saved_test = test.read_text()
    unsaved_test = saved_test.replace('t.Skip("TODO: add test cases for New")', 't.Log("ran edited test")')
    unsaved_test += '\nfunc TestNeighbor(t *testing.T) { t.Fatal("wrong test") }\n'
    changed(test, 4, unsaved_test)
    ident = click(match(service, 'Run test TestNew'))
    received = set()
    while received != {'reply', 'log', 'notification'}:
        message = recv()
        if message.get('id') == ident:
            received.add('reply')
        elif message.get('method') == 'window/logMessage':
            assert 'ran edited test' in message['params']['message'], message
            received.add('log')
        elif message.get('method') == 'window/showMessage':
            assert message['params']['message'] == 'TestNew: passed.', message
            received.add('notification')
        else:
            raise AssertionError(message)
    assert test.read_text() == saved_test

    changed(service, 5, valid_source + """
func Probe(p *Postgres, ids []string) (User, error) {
    var user User
    var err error
    user, err = p.Fetch(ids...)
    p.Emit(42)
    return p.FetchNext(user, err)
}
""")
    for title, signature in {
        'Create Fetch on Postgres': 'Fetch(ids ...string) (User, error)',
        'Create Emit on Postgres': 'Emit(arg1 int)',
        'Create FetchNext on Postgres': 'FetchNext(user User, err error) (User, error)',
    }.items():
        candidate = match(service, title)
        preview = result('textDocument/hover', {'textDocument': {'uri': service.as_uri()},
            'position': candidate['arguments'][0]['position']})
        assert signature in preview['contents']['value'], preview

    assert refresh_count == 7, refresh_count

    service.write_text(valid_source)
    changed(service, 6)
    workbench = root / 'workbench.go'
    work_test = root / 'workbench_test.go'
    workbench.write_text('''package repo

type UserProfile struct {
    UserID string `db:"user_id"`
    Name string
}

type UserProfileDTO struct {
    UserID string
    Name string
    Extra int
}

type WorkRepository interface { Fetch() (UserProfile, error) }
type WorkStore struct{}
func (WorkStore) Fetch() (UserProfile, error) { return UserProfile{}, nil }

func Discard(s WorkStore) (UserProfile, error) {
    user, _ := s.Fetch()
    return user, nil
}

func Wrapped(e error) error {
    if e != nil {
        return e
    }
    return nil
}

func MakeInvoice(id int) any { return Invoice{ID: id, Total: 10} }
func PrintInvoice(id int) (string, error) { return formatInvoice(id) }
func ConvertBack() {}
''')
    open_file(workbench)
    work_version = 1

    def work_changed(text=None):
        global work_version
        work_version += 1
        changed(workbench, work_version, text)

    def click_edit(command, confirm=False, show=False):
        ident = click(command)
        msg = recv()
        if confirm:
            assert msg['method'] == 'window/showMessageRequest', msg
            send(dict(id=msg['id'], result={'title': 'Apply'}))
            msg = recv()
        apply_edit(msg)
        if show:
            assert recv()['method'] == 'window/showDocument'
        assert recv()['id'] == ident
        work_changed()

    def action_at(title, fragment, selection=None):
        line = next(i for i, text in enumerate(workbench.read_text().splitlines()) if fragment in text)
        character = workbench.read_text().splitlines()[line].index(fragment)
        start = {'line': line, 'character': character}
        end = {'line': line, 'character': character + (selection or 0)}
        options = {'textDocument': {'uri': workbench.as_uri()}, 'range': {'start': start, 'end': end}, 'context': {'diagnostics': []}}
        return next(action['command'] for action in result('textDocument/codeAction', options) if action['title'].startswith(title))

    click_edit(match(workbench, 'Create struct Invoice'), show=True)
    assert 'type Invoice struct' in workbench.read_text()
    click_edit(match(workbench, 'Create function formatInvoice'), show=True)
    assert 'func formatInvoice(id int) (string, error)' in workbench.read_text()
    click_edit(match(workbench, 'Handle error'))
    assert 'return UserProfile{}, err' in workbench.read_text()
    click_edit(action_at('Wrap error', 'return e', len('return e')), show=True)
    assert 'fmt.Errorf("add context: %w", e)' in workbench.read_text()

    mapper = match(workbench, 'Generate mapper UserProfile → UserProfileDTO')
    before_mapping = workbench.read_text()
    ident = click(mapper)
    warning = recv()
    assert warning['method'] == 'window/showMessageRequest' and 'Extra' in warning['params']['message']
    send(dict(id=warning['id'], result={'title': 'Cancel'}))
    assert recv()['id'] == ident and workbench.read_text() == before_mapping
    ident = click(mapper)
    warning = recv()
    work_changed()
    send(dict(id=warning['id'], result={'title': 'Apply'}))
    assert recv()['id'] == ident and workbench.read_text() == before_mapping
    click_edit(match(workbench, 'Generate mapper UserProfile → UserProfileDTO'), confirm=True, show=True)
    assert 'UserID: src.UserID' in workbench.read_text()

    click_edit(action_at('Generate constructor NewUserProfile from selected fields', 'UserID string', len('UserID')),
               confirm=True, show=True)
    assert 'func NewUserProfile(userID string) *UserProfile' in workbench.read_text()
    click_edit(next(command for title, command in lenses(workbench).items() if title == 'Add JSON tags to UserProfile'), confirm=True)
    assert '`db:"user_id" json:"user_id"`' in workbench.read_text()

    click_edit(match(workbench, 'Create table test TestConvertBack'), show=True)
    assert 't.Run(tt.name' in work_test.read_text()
    changed(work_test, 2)
    click_edit(match(workbench, 'Create benchmark BenchmarkConvertBack'), show=True)
    assert re.search(r'func BenchmarkConvertBack\(b \*[A-Za-z0-9_]+\.B\)', work_test.read_text()), work_test.read_text()
    changed(work_test, 3)

    for marker, expected in [('err.if', 'return UserProfile{}, err'), ('items.ra', 'range items')]:
        snippet_text = workbench.read_text() + f"\nfunc Suggestions(err error, items []int) (UserProfile, error) {{\n    {marker}\n    return UserProfile{{}}, nil\n}}\n"
        work_changed(snippet_text)
        line = next(i for i, text in enumerate(snippet_text.splitlines()) if marker in text)
        items = result('textDocument/completion', {'textDocument': {'uri': workbench.as_uri()},
            'position': {'line': line, 'character': len(snippet_text.splitlines()[line])}})
        assert items and any(expected in item['textEdit']['newText'] for item in items), (marker, items)
    work_changed()

    adapter = root / 'adapter'
    adapter.mkdir()
    (adapter / 'go.mod').write_text('module example.com/adapter\n\ngo 1.25.0\n')
    external = adapter / 'adapter.go'
    external.write_text('''package adapter
import "example.com/repo"
type External struct{}
func (External) Fetch() (repo.UserProfile, error) { return repo.UserProfile{}, nil }
func Call() error { return repo.Wrapped(nil) }
''')
    (root / 'go.work').write_text('go 1.25.0\n\nuse (\n .\n ./adapter\n)\n')
    open_file(external)
    external_overlay = external.read_text().replace('External', 'UnsavedExternal')
    changed(external, 2, external_overlay)
    using_gopls = os.environ.get('ZED_GO_GOPLS') not in (None, '', 'off')
    nav = action_at('Implementations', 'WorkRepository')
    ident = click(nav)
    seen_reply, shown = False, False
    while not (seen_reply and shown):
        msg = recv()
        if msg.get('id') == ident:
            seen_reply = True
        elif msg.get('method') == 'window/showMessageRequest':
            actions = msg['params']['actions']
            remote = [action for action in actions if 'adapter.go' in action['title']]
            assert remote, actions
            assert 'UnsavedExternal' in remote[0]['title'], actions
            send(dict(id=msg['id'], result=remote[0]))
        elif msg.get('method') == 'window/showDocument':
            expected = external if using_gopls else workbench
            assert msg['params']['uri'] == expected.as_uri(), msg
            shown = True
        else:
            raise AssertionError(msg)

    if using_gopls:
        ident = click(action_at('Usages of Wrapped', 'Wrapped(e'))
        seen_reply, shown = False, False
        while not (seen_reply and shown):
            msg = recv()
            if msg.get('id') == ident:
                seen_reply = True
            else:
                assert msg['method'] == 'window/showDocument' and msg['params']['uri'] == external.as_uri(), msg
                shown = True

    changed(test, 5, saved_test.replace('t.Skip("TODO: add test cases for New")', 't.Fatal("broken case")'))
    ident = click(match(service, 'Run test TestNew'))
    seen_reply, shown = False, False
    while not (seen_reply and shown):
        msg = recv()
        if msg.get('id') == ident:
            seen_reply = True
        elif msg.get('method') == 'window/showMessageRequest':
            assert 'broken case' in msg['params']['message'], msg
            send(dict(id=msg['id'], result={'title': 'Open failure'}))
        elif msg.get('method') == 'window/showDocument':
            assert msg['params']['uri'] == test.as_uri(), msg
            shown = True
        elif msg.get('method') != 'window/logMessage':
            raise AssertionError(msg)
    retry = match(service, 'Rerun failed TestNew')
    changed(test, 6, saved_test.replace('t.Skip("TODO: add test cases for New")', 't.Log("fixed case")'))
    ident = click(retry)
    received = set()
    while received != {'reply', 'log', 'notification'}:
        msg = recv()
        if msg.get('id') == ident:
            received.add('reply')
        elif msg.get('method') == 'window/logMessage':
            assert 'fixed case' in msg['params']['message'], msg
            received.add('log')
        elif msg.get('method') == 'window/showMessage':
            assert msg['params']['message'] == 'TestNew: passed.', msg
            received.add('notification')
        else:
            raise AssertionError(msg)
    assert match(service, 'Run test TestNew')

    assert result('shutdown') is None
    send(dict(method='exit'))
    assert p.wait(timeout=5) == 0
    service.write_text(valid_source)
    test.write_text(saved_test.replace('import "testing"', 'import ("context"; "testing")') + """
func TestFake(t *testing.T) {
    f := &fakeRepository{
        LoadFunc: func(_ context.Context, args ...string) ([]string, error) { return args, nil },
    }
    args := []string{"before"}
    got, err := f.Load(context.Background(), args...)
    args[0] = "after"
    if err != nil || len(got) != 1 || f.LoadCalls[0].Arg2[0] != "before" {
        t.Fatalf("unexpected fake result: %v, %v, calls %v", got, err, f.LoadCalls)
    }
}
""")
    subprocess.run(['go', 'test', '-v', './...'], cwd=root, check=True)
    print('LSP smoke test passed')
