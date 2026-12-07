package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "lsp" {
		if err := serveGoPackages(os.Stdin, os.Stdout); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "module" {
		os.Exit(runModule(os.Args[2:]))
	}
	if err := newFile(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func newFile(args []string) error {
	flags := flag.NewFlagSet("gonew", flag.ContinueOnError)
	dir := flags.String("dir", ".", "base directory for relative paths")
	pkg := flags.String("package", "", "explicit package name")
	open := flags.Bool("open", false, "open the created file in Zed")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() > 1 {
		return errors.New("usage: gonew [-package name] [path/to/file.go]")
	}
	base, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	name := flags.Arg(0)
	if name == "" {
		fmt.Printf("Folder: %s\nNew Go file (e.g. handler or internal/api/handler.go): ", base)
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		name = strings.TrimSpace(line)
		if name == "" {
			return nil
		}
	}
	if !strings.HasSuffix(name, ".go") {
		name += ".go"
	}
	if !regexp.MustCompile(`^[[:alnum:]][[:alnum:]_.-]*\.go$`).MatchString(filepath.Base(name)) {
		return fmt.Errorf("invalid Go file name: %s", filepath.Base(name))
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	path = filepath.Clean(path)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("already exists: %s", path)
	}
	packageName, starter, err := packageFor(path, *pkg)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o777); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o666)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString(goFileBody(packageName, starter))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	fmt.Printf("Created %s (package %s)\n", path, packageName)
	if *open {
		line := 3
		if starter {
			line = 4
		}
		return openInZed(path, line)
	}
	return nil
}

func goFileBody(packageName string, starter bool) string {
	body := "package " + packageName + "\n\n"
	if starter {
		body += "func main() {\n\t\n}\n"
	}
	return body
}

func packageFor(path, explicit string) (string, bool, error) {
	if explicit != "" && (!token.IsIdentifier(explicit) || explicit == "_") {
		return "", false, fmt.Errorf("invalid Go package name: %s", explicit)
	}
	dir := filepath.Dir(path)
	files, err := os.ReadDir(dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", false, err
	}
	normal := make(map[string]bool)
	tests := make(map[string]bool)
	for _, entry := range files {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || name[0] == '.' || name[0] == '_' {
			continue
		}
		file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, name), nil, parser.PackageClauseOnly)
		if err != nil || file.Name.Name == "_" {
			continue
		}
		if strings.HasSuffix(name, "_test.go") {
			tests[file.Name.Name] = true
		} else {
			normal[file.Name.Name] = true
		}
	}
	if explicit != "" {
		return explicit, explicit == "main" && filepath.Base(path) == "main.go" && len(normal) == 0, nil
	}
	if strings.HasSuffix(path, "_test.go") && len(tests) == 1 {
		for name := range tests {
			return name, false, nil
		}
	}
	if len(normal) == 0 {
		for name := range tests {
			normal[strings.TrimSuffix(name, "_test")] = true
		}
	}
	if len(normal) > 1 {
		return "", false, fmt.Errorf("multiple Go packages in %s, use gonew -package NAME PATH", dir)
	}
	for name := range normal {
		return name, false, nil
	}
	if filepath.Base(path) == "main.go" {
		return "main", true, nil
	}
	name := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, filepath.Base(dir))
	if !token.IsIdentifier(name) || name == "main" {
		name = "app"
	}
	return name, false, nil
}

func openInZed(path string, line int) error {
	cli, err := exec.LookPath("zed")
	if err != nil {
		cli = "/Applications/Zed.app/Contents/MacOS/cli"
	}
	command := exec.Command(cli, fmt.Sprintf("%s:%d:1", path, line))
	command.Stdout, command.Stderr = os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		return fmt.Errorf("file created, could not open it in Zed: %w", err)
	}
	return nil
}

func runModule(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: zed-go module DIR COMMAND [ARGS...]")
		return 2
	}
	dir, err := filepath.Abs(args[0])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for {
		if info, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil && !info.IsDir() {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			fmt.Fprintln(os.Stderr, "No go.mod found. Open a file within the Go module or cd into it.")
			return 1
		}
		dir = parent
	}
	command := exec.Command(args[1], args[2:]...)
	command.Dir = dir
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Run(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && exit.ExitCode() >= 0 {
			return exit.ExitCode()
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}
