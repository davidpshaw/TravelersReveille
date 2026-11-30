// Command doccheck enforces reveille's comment rule: every Go function and
// method, and every named JavaScript function, must have a doc comment that
// explains its purpose, its parameters and its return value.
//
// For Go, the comment must start with the function's name and contain a
// "Parameters:" and a "Returns:" section. For JavaScript, the function must
// have a /** ... */ comment with an @returns tag (and @param for each
// parameter). Run it from the repository root:
//
//	go run ./tools/doccheck
//
// It prints every problem and exits with status 1 if there are any.
package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// skipDirs are folders whose code we don't own and don't check.
var skipDirs = map[string]bool{"third_party": true, ".git": true, "node_modules": true}

// main walks the repository, checks every file and reports the result.
//
// Parameters: none.
//
// Returns: nothing; exits with status 1 if any problem is found.
func main() {
	var problems []string
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		switch filepath.Ext(path) {
		case ".go":
			problems = append(problems, checkGo(path)...)
		case ".js":
			problems = append(problems, checkJS(path)...)
		}
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	for _, p := range problems {
		fmt.Println(p)
	}
	if len(problems) > 0 {
		fmt.Printf("\n%d function(s) need a doc comment fix\n", len(problems))
		os.Exit(1)
	}
	fmt.Println("doccheck: every function is documented")
}

// checkGo checks every function and method declaration in one Go file.
//
// Parameters:
//   - path: the file to check.
//
// Returns:
//   - []string: one message per problem, as "file:line: message".
func checkGo(path string) []string {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", path, err)}
	}
	var out []string
	for _, decl := range f.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		pos := fset.Position(fn.Pos())
		where := fmt.Sprintf("%s:%d: %s", path, pos.Line, fn.Name.Name)
		if fn.Doc == nil {
			out = append(out, where+": missing doc comment")
			continue
		}
		text := fn.Doc.Text()
		if !strings.HasPrefix(text, fn.Name.Name+" ") {
			out = append(out, where+": comment should start with the function name")
		}
		if !strings.Contains(text, "Parameters:") {
			out = append(out, where+`: missing "Parameters:" section`)
		}
		if !strings.Contains(text, "Returns:") {
			out = append(out, where+`: missing "Returns:" section`)
		}
	}
	return out
}

// jsFunc matches a named JavaScript function declaration and captures its
// name and parameter list.
var jsFunc = regexp.MustCompile(`(?m)^[ \t]*(?:async\s+)?function\s+([A-Za-z_$][\w$]*)\s*\(([^)]*)\)`)

// checkJS checks every named function in one JavaScript file has a JSDoc
// comment right above it, with @param for each parameter and @returns.
//
// Parameters:
//   - path: the file to check.
//
// Returns:
//   - []string: one message per problem, as "file:line: message".
func checkJS(path string) []string {
	b, err := os.ReadFile(path)
	if err != nil {
		return []string{fmt.Sprintf("%s: %v", path, err)}
	}
	src := string(b)
	var out []string
	for _, m := range jsFunc.FindAllStringSubmatchIndex(src, -1) {
		name := src[m[2]:m[3]]
		params := src[m[4]:m[5]]
		line := strings.Count(src[:m[0]], "\n") + 1
		where := fmt.Sprintf("%s:%d: %s", path, line, name)

		before := strings.TrimRight(src[:m[0]], " \t\n")
		if !strings.HasSuffix(before, "*/") {
			out = append(out, where+": missing JSDoc comment")
			continue
		}
		start := strings.LastIndex(before, "/**")
		if start < 0 {
			out = append(out, where+": comment must be a /** JSDoc */ comment")
			continue
		}
		doc := before[start:]
		if !strings.Contains(doc, "@returns") {
			out = append(out, where+": missing @returns")
		}
		for _, p := range strings.Split(params, ",") {
			p = strings.TrimPrefix(strings.TrimSpace(strings.SplitN(p, "=", 2)[0]), "...")
			if p != "" && !regexp.MustCompile(`@param\s+\{[^}]*\}\s+\[?(\.\.\.)?`+regexp.QuoteMeta(p)+`\b`).MatchString(doc) {
				out = append(out, where+": missing @param for "+p)
			}
		}
	}
	return out
}
