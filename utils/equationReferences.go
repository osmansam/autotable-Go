package utils

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"

	"github.com/osmansam/autotableGo/models"
)

// EquationReference is one value an equation reads: a field of the same record
// (Object is empty) or a field of the record linked through Object.
type EquationReference struct {
	Object string
	Field  string
}

// ParseEquationReferences lists the values an equation reads, in order, and
// rejects anything EvaluateEquationWithContext cannot calculate.
func ParseEquationReferences(equation string) ([]EquationReference, error) {
	expr, err := parser.ParseExpr(equation)
	if err != nil {
		return nil, fmt.Errorf("the calculation is not complete or contains an unknown symbol")
	}
	var references []EquationReference
	seen := map[EquationReference]bool{}
	add := func(reference EquationReference) {
		if !seen[reference] {
			seen[reference] = true
			references = append(references, reference)
		}
	}
	var walk func(ast.Node) error
	walk = func(node ast.Node) error {
		switch n := node.(type) {
		case *ast.BinaryExpr:
			if n.Op != token.ADD && n.Op != token.SUB && n.Op != token.MUL && n.Op != token.QUO {
				return fmt.Errorf("only + - * / and brackets can be used")
			}
			if err := walk(n.X); err != nil {
				return err
			}
			return walk(n.Y)
		case *ast.UnaryExpr:
			if n.Op != token.ADD && n.Op != token.SUB {
				return fmt.Errorf("only + - * / and brackets can be used")
			}
			return walk(n.X)
		case *ast.ParenExpr:
			return walk(n.X)
		case *ast.BasicLit:
			if n.Kind == token.INT || n.Kind == token.FLOAT {
				return nil
			}
		case *ast.Ident:
			add(EquationReference{Field: n.Name})
			return nil
		case *ast.SelectorExpr:
			if object, ok := n.X.(*ast.Ident); ok {
				add(EquationReference{Object: object.Name, Field: n.Sel.Name})
				return nil
			}
		}
		return fmt.Errorf("only + - * / and brackets can be used")
	}
	if err := walk(expr); err != nil {
		return nil, err
	}
	return references, nil
}

// EquationSchemas maps each link field to the collection it points to.
func EquationSchemas(fields []models.Field) map[string]string {
	schemas := map[string]string{}
	for _, field := range fields {
		if field.ObjectSchemaName != "" {
			schemas[field.Name] = field.ObjectSchemaName
		}
	}
	return schemas
}

// OrderEquationFields returns the calculated fields so that each one follows
// the calculated fields it reads. Fields in a circle keep their own order and
// are reported by name.
func OrderEquationFields(fields []models.Field) (ordered []models.Field, circular string) {
	calculated := map[string]models.Field{}
	for _, field := range fields {
		if field.Equation != "" {
			calculated[field.Name] = field
		}
	}
	state := map[string]int{}
	var visit func(models.Field)
	visit = func(field models.Field) {
		state[field.Name] = 1
		references, _ := ParseEquationReferences(field.Equation)
		for _, reference := range references {
			next, ok := calculated[reference.Field]
			if !ok || reference.Object != "" {
				continue
			}
			if state[next.Name] == 1 {
				circular = field.Name
			} else if state[next.Name] == 0 {
				visit(next)
			}
		}
		state[field.Name] = 2
		ordered = append(ordered, field)
	}
	for _, field := range fields {
		if field.Equation != "" && state[field.Name] == 0 {
			visit(field)
		}
	}
	return ordered, circular
}
