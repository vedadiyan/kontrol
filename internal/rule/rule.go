// Copyright (c) 2025 Pouya Vedadiyan. All rights reserved.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package rule runs ExQL expressions for requests. It checks them in advance,
// because a mistake in a rule must not let a request pass.
package rule

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/vedadiyan/exql"
	"github.com/vedadiyan/exql/lang"

	"github.com/vedadiyan/kontrol/internal/pipeline"
)

type (
	// Rule is an expression that was checked. It is safe for concurrent use.
	Rule struct {
		text string
		expr lang.ExprNode
		refs Refs
		// locals are the variables for the items of a list.
		locals []string
	}

	// Template is a text with expressions in ${ }.
	Template struct {
		parts []any
		refs  Refs
	}
)

// Compile checks an expression and returns it as a rule.
func Compile(text string) (*Rule, error) {
	return compile(text, nil)
}

// compile checks an expression, which can also use the variables in locals.
func compile(text string, locals []string) (*Rule, error) {
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("expression is empty")
	}
	expr, err := exql.Parse(text)
	if err != nil {
		return nil, fmt.Errorf("expression %q: %w", text, err)
	}
	out := &Rule{text: text, expr: expr, locals: locals}
	if err := out.check(expr); err != nil {
		return nil, fmt.Errorf("expression %q: %w", text, err)
	}
	return out, nil
}

// Refs returns what the rule uses.
func (r *Rule) Refs() Refs {
	return r.refs
}

// String returns the expression.
func (r *Rule) String() string {
	return r.text
}

// Evaluate returns the value of the expression. A panic in a function of ExQL is
// returned as an error.
func (r *Rule) Evaluate(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (out lang.Value, err error) {
	defer func() {
		if p := recover(); p != nil {
			out, err = nil, fmt.Errorf("expression %q: %v", r.text, p)
		}
	}()
	scope := newScope(ctx, responseNode, request)
	out, err = r.expr.Evaluate(scope)
	if err == nil {
		err = scope.err
	}
	if err != nil {
		return nil, fmt.Errorf("expression %q: %w", r.text, err)
	}
	return out, nil
}

// Bool returns the value of a condition. Every other type than a boolean is an
// error, so that a mistake does not count as true.
func (r *Rule) Bool(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (bool, error) {
	value, err := r.Evaluate(ctx, responseNode, request)
	if err != nil {
		return false, err
	}
	switch value := value.(type) {
	case lang.BoolValue:
		{
			return bool(value), nil
		}
	case bool:
		{
			return value, nil
		}
	default:
		{
			return false, fmt.Errorf("expression %q: expected boolean but got %T", r.text, value)
		}
	}
}

// Text returns the value of the expression as text.
func (r *Rule) Text(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (string, error) {
	value, err := r.Evaluate(ctx, responseNode, request)
	if err != nil {
		return "", err
	}
	out, err := toText(value)
	if err != nil {
		return "", fmt.Errorf("expression %q: %w", r.text, err)
	}
	return out, nil
}

// CompileTemplate checks the expressions in a text. Write $${ for a literal ${.
func CompileTemplate(text string) (*Template, error) {
	return compileTemplate(text, nil)
}

// compileTemplate checks a text whose expressions can also use the variables in
// locals.
func compileTemplate(text string, locals []string) (*Template, error) {
	out := new(Template)
	literal := new(strings.Builder)
	for text != "" {
		i := strings.Index(text, "${")
		if i < 0 {
			break
		}
		if i > 0 && text[i-1] == '$' {
			literal.WriteString(text[:i-1])
			literal.WriteString("${")
			text = text[i+2:]
			continue
		}
		literal.WriteString(text[:i])
		text = text[i+2:]
		end := endOfExpression(text)
		if end < 0 {
			return nil, fmt.Errorf("expression ${%s is not closed", text)
		}
		rule, err := compile(text[:end], locals)
		if err != nil {
			return nil, err
		}
		if literal.Len() != 0 {
			out.parts = append(out.parts, literal.String())
			literal.Reset()
		}
		out.parts = append(out.parts, rule)
		out.refs.Add(rule.refs)
		text = text[end+1:]
	}
	literal.WriteString(text)
	if literal.Len() != 0 {
		out.parts = append(out.parts, literal.String())
	}
	return out, nil
}

// Refs returns what the template uses.
func (t *Template) Refs() Refs {
	return t.refs
}

// Execute returns the text with the values of its expressions.
func (t *Template) Execute(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request) (string, error) {
	return t.ExecuteWith(ctx, responseNode, request, nil)
}

// ExecuteWith returns the text like Execute, but passes the value of every expression
// to escape first. This is needed where a character in a value has a meaning.
func (t *Template) ExecuteWith(ctx context.Context, responseNode pipeline.ResponseNode, request *http.Request, escape func(string) (string, error)) (string, error) {
	if len(t.parts) == 1 && escape == nil {
		return t.part(ctx, 0, responseNode, request)
	}
	out := new(strings.Builder)
	for i := range t.parts {
		text, err := t.part(ctx, i, responseNode, request)
		if _, ok := t.parts[i].(*Rule); ok && escape != nil && err == nil {
			text, err = escape(text)
		}
		if err != nil {
			return "", err
		}
		out.WriteString(text)
	}
	return out.String(), nil
}

// part returns the text of one part.
func (t *Template) part(ctx context.Context, i int, responseNode pipeline.ResponseNode, request *http.Request) (string, error) {
	switch part := t.parts[i].(type) {
	case *Rule:
		{
			return part.Text(ctx, responseNode, request)
		}
	default:
		{
			return part.(string), nil
		}
	}
}

// endOfExpression returns the index of the brace that closes an expression, or -1.
// Braces in strings do not count.
func endOfExpression(text string) int {
	quote := byte(0)
	for i := 0; i < len(text); i++ {
		switch c := text[i]; {
		case quote != 0 && c == '\\':
			{
				i++
			}
		case quote != 0:
			{
				if c == quote {
					quote = 0
				}
			}
		case c == '\'' || c == '"':
			{
				quote = c
			}
		case c == '}':
			{
				return i
			}
		}
	}
	return -1
}
