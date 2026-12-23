package engine

import (
	"reflect"
	"strings"

	"github.com/dop251/goja/ast"
	"github.com/dop251/goja/token"
)

// findChanged marks the object literals that may not hold at runtime what
// they were written with: one of their properties is assigned or deleted, or
// they are passed to a call, which may do so. It also marks the names that are
// assigned again. esbuild gives every name of the bundle its own spelling, so a
// name inside a function is the top-level one when it is spelled like it.
func (d *definitions) findChanged(body []ast.Statement) {
	walkNodes(reflect.ValueOf(body), func(node any) {
		switch n := node.(type) {
		case *ast.AssignExpression:
			d.changeTarget(n.Left)
		case *ast.ForIntoExpression:
			d.changeTarget(n.Expression)
		case *ast.UnaryExpression:
			if n.Operator == token.DELETE || n.Operator == token.INCREMENT || n.Operator == token.DECREMENT {
				d.changeTarget(n.Operand)
			}
		case *ast.CallExpression:
			for _, arg := range changedArguments(n) {
				d.changeObject(arg)
			}
		case *ast.NewExpression:
			for _, arg := range n.ArgumentList {
				d.changeObject(arg)
			}
		}
	})
}

// changedArguments returns the arguments a call may change: all of them,
// except for esbuild's own __export and the functions of Object and JSON.
func changedArguments(call *ast.CallExpression) []ast.Expression {
	switch callee := call.Callee.(type) {
	case *ast.Identifier:
		if strings.HasPrefix(callee.Name.String(), "__export") {
			return nil
		}
	case *ast.DotExpression:
		of, ok := callee.Left.(*ast.Identifier)
		if !ok || (of.Name != "Object" && of.Name != "JSON") {
			break
		}
		switch callee.Identifier.Name {
		case "assign", "defineProperty", "defineProperties", "setPrototypeOf":
			return call.ArgumentList[:min(1, len(call.ArgumentList))]
		}
		return nil
	}
	return call.ArgumentList
}

// changeTarget marks what an assignment to target changes.
func (d *definitions) changeTarget(target ast.Expression) {
	switch t := target.(type) {
	case *ast.Identifier:
		d.reassigned[t.Name.String()] = true
	case *ast.DotExpression:
		d.changeObject(t.Left)
	case *ast.BracketExpression:
		d.changeObject(t.Left)
	case *ast.ArrayPattern, *ast.ObjectPattern:
		walkNodes(reflect.ValueOf(t), func(node any) {
			switch n := node.(type) {
			case *ast.Identifier, *ast.DotExpression, *ast.BracketExpression:
				d.changeTarget(n.(ast.Expression))
			}
		})
	}
}

// changeObject marks what a change of the object owner stands for reaches: the
// object it names or, for a.b, any object inside a, but not a itself.
func (d *definitions) changeObject(owner ast.Expression) {
	root := owner
	for {
		switch o := root.(type) {
		case *ast.DotExpression:
			root = o.Left
			continue
		case *ast.BracketExpression:
			root = o.Left
			continue
		}
		break
	}
	if root == owner {
		d.change(root)
	} else {
		d.changeHeld(root, 0)
	}
}

// change marks the object literal value leads to and the ones inside it.
func (d *definitions) change(value ast.Expression) {
	object, _, names := d.resolve(value, "", false)
	if names == nil && (object == nil || d.changed[object]) {
		return
	}
	if object != nil {
		d.changed[object] = true
	}
	d.changeHeld(value, 0)
}

// changeHeld marks the objects inside the one value leads to.
func (d *definitions) changeHeld(value ast.Expression, depth int) {
	object, _, names := d.resolve(value, "", false)
	for _, local := range names {
		d.change(d.decls[local].value)
	}
	if object == nil || depth >= maxAliases {
		return
	}
	for _, prop := range object.Value {
		switch p := prop.(type) {
		case *ast.SpreadElement:
			d.changeHeld(p.Expression, depth+1)
		case *ast.PropertyShort:
			d.change(&p.Name)
		case *ast.PropertyKeyed:
			d.change(p.Value)
		}
	}
}

// walkNodes calls visit with a pointer to every struct of the syntax tree in v.
func walkNodes(v reflect.Value, visit func(node any)) {
	switch v.Kind() {
	case reflect.Interface, reflect.Pointer:
		if !v.IsNil() {
			walkNodes(v.Elem(), visit)
		}
	case reflect.Slice:
		for i := range v.Len() {
			walkNodes(v.Index(i), visit)
		}
	case reflect.Struct:
		if v.CanAddr() {
			visit(v.Addr().Interface())
		}
		for i := range v.NumField() {
			// DeclarationList repeats the var statements of a function's body.
			if f := v.Type().Field(i); f.IsExported() && f.Name != "DeclarationList" {
				walkNodes(v.Field(i), visit)
			}
		}
	}
}
