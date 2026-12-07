"""Exercise the language server through its stdio protocol."""

import atexit
import json
import os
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
    p = subprocess.Popen([binary, 'lsp'], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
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
        'window': {'showDocument': {'support': True}}}})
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
