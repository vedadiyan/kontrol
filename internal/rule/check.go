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

package rule

import (
	"fmt"
	"slices"
	"strings"

	"github.com/vedadiyan/exql"
	"github.com/vedadiyan/exql/lang"
)

// variables are the names that a rule can use, apart from the libraries.
var variables = []string{"request", "response", "vars", "client", "error", "null"}

// keywords are the words of ExQL that cannot be the name of a variable.
var keywords = []string{"and", "or", "not", "in", "true", "false"}

// check returns an error for unknown names, so that a mistake is found when the
// configuration is read, and not with the first request.
func (r *Rule) check(nodes ...lang.ExprNode) error {
	for _, node := range nodes {
		var err error
		switch node := node.(type) {
		case *lang.BinaryOpNode:
			{
				err = r.check(node.Left, node.Right)
			}
		case *lang.UnaryOpNode:
			{
				err = r.check(node.Operand)
			}
		case *lang.VariableNode:
			{
				if !slices.Contains(variables, node.Name) && !slices.Contains(r.locals, node.Name) {
					err = fmt.Errorf("unknown variable %q, use one of %s", node.Name, strings.Join(variables, ", "))
				}
				r.refs.AllVars = r.refs.AllVars || node.Name == "vars"
			}
		case *lang.FieldAccessNode:
			{
				if name, ok := node.Object.(*lang.VariableNode); ok && (name.Name == "request" || name.Name == "response") {
					return fmt.Errorf("%s has no fields, use a function such as http.method(%s)", name.Name, name.Name)
				}
				if name, ok := node.Object.(*lang.VariableNode); ok && name.Name == "vars" {
					r.refs.Vars = append(r.refs.Vars, node.Field)
					continue
				}
				err = r.check(node.Object)
			}
		case *lang.IndexAccessNode:
			{
				err = r.check(node.Object, node.Index)
			}
		case *lang.RangeNode:
			{
				for _, position := range []lang.Value{node.Begin, node.End} {
					if position, ok := position.(lang.ExprNode); ok && err == nil {
						err = r.check(position)
					}
				}
			}
		case *lang.ListNode:
			{
				err = r.check(node.Elements...)
			}
		case *lang.FunctionCallNode:
			{
				err = r.checkFunction(node)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// checkFunction returns an error if a function does not exist.
func (r *Rule) checkFunction(node *lang.FunctionCallNode) error {
	if node.Namespace == nil {
		if !slices.Contains(functions, node.Name) {
			return fmt.Errorf("unknown function %q, use one of %s", node.Name, strings.Join(functions, ", "))
		}
		switch node.Name {
		case "body":
			{
				r.refs.RequestBody = true
			}
		case "message":
			{
				if err := r.checkMessage(node.Args); err != nil {
					return err
				}
			}
		case "service":
			{
				name, ok := literal(node.Args)
				if !ok {
					return fmt.Errorf("service needs the id of a filter, such as service('auth')")
				}
				r.refs.Services = append(r.refs.Services, name)
			}
		}
		return r.check(node.Args...)
	}

	name, ok := node.Namespace.(*lang.VariableNode)
	if !ok {
		return fmt.Errorf("%q is not a function of a library", node.Name)
	}
	library, ok := libraries[name.Name].(*exql.DefaultContext)
	if !ok {
		return fmt.Errorf("unknown library %q", name.Name)
	}
	if library.GetFunction(node.Name) == nil {
		return fmt.Errorf("unknown function \"%s.%s\"", name.Name, node.Name)
	}
	if name.Name == "http" && node.Name == "body" {
		variable := ""
		if len(node.Args) == 1 {
			if argument, ok := node.Args[0].(*lang.VariableNode); ok {
				variable = argument.Name
			}
		}
		isRequest := variable == "request"
		r.refs.RequestBody = r.refs.RequestBody || isRequest
		r.refs.ResponseBody = r.refs.ResponseBody || !isRequest
	}
	return r.check(node.Args...)
}

// literal returns the text if the only argument is one.
func literal(args []lang.ExprNode) (string, bool) {
	if len(args) != 1 {
		return "", false
	}
	node, ok := args[0].(*lang.LiteralNode)
	if !ok {
		return "", false
	}
	switch value := node.Value.(type) {
	case lang.StringValue:
		{
			return string(value), true
		}
	case string:
		{
			return value, true
		}
	default:
		{
			return "", false
		}
	}
}
