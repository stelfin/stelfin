// Package moneyfloat checks payment code for floating-point amounts.
package moneyfloat

import (
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/buildssa"
	"golang.org/x/tools/go/ssa"
)

// Analyzer reports floating-point uses in payment code.
var Analyzer = &analysis.Analyzer{
	Name:     "moneyfloat",
	Doc:      "report floating-point types, ParseFloat and JSON numbers decoded into interface values",
	Requires: []*analysis.Analyzer{buildssa.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	covered := map[token.Pos]bool{}
	line := func(pos token.Pos) token.Pos {
		file := pass.Fset.File(pos)
		return file.LineStart(file.Line(pos))
	}
	for _, file := range pass.Files {
		for _, group := range file.Comments {
			for _, c := range group.List {
				if reason, ok := strings.CutPrefix(c.Text, "//money:float-ok "); ok && strings.TrimSpace(reason) != "" {
					covered[line(c.Pos())] = true
				}
			}
		}
	}
	report := func(pos token.Pos, message string) {
		if pos.IsValid() && !covered[line(pos)] {
			covered[line(pos)] = true
			pass.Reportf(pos, "%s", message)
		}
	}
	for id, obj := range pass.TypesInfo.Uses {
		switch v := obj.(type) {
		case *types.TypeName:
			if isFloat(v.Type()) {
				report(id.Pos(), "floating-point type in payment code; use internal/money")
			}
		case *types.Func:
			if v.Pkg() != nil && v.Pkg().Path() == "strconv" && v.Name() == "ParseFloat" {
				report(id.Pos(), "strconv.ParseFloat in payment code; use money.Parse")
			}
		}
	}
	for id, obj := range pass.TypesInfo.Defs {
		if v, ok := obj.(*types.Var); ok && isFloat(v.Type()) {
			report(id.Pos(), "floating-point value in payment code; use internal/money")
		}
	}
	for _, fn := range pass.ResultOf[buildssa.Analyzer].(*buildssa.SSA).SrcFuncs {
		checkDecoders(fn, report)
	}
	return nil, nil
}

func isFloat(t types.Type) bool {
	b, ok := t.Underlying().(*types.Basic)
	return ok && b.Info()&types.IsFloat != 0
}

func checkDecoders(fn *ssa.Function, report func(token.Pos, string)) {
	uses := map[ssa.Value][]*ssa.BasicBlock{}
	for _, block := range fn.DomPreorder() {
		for _, inst := range block.Instrs {
			call, ok := inst.(*ssa.Call)
			if !ok {
				continue
			}
			callee := call.Common().StaticCallee()
			if callee == nil || callee.Pkg == nil || callee.Pkg.Pkg.Path() != "encoding/json" || callee.Signature.Recv() == nil {
				continue
			}
			decoder := call.Call.Args[0]
			switch callee.Name() {
			case "UseNumber":
				uses[decoder] = append(uses[decoder], block)
			case "Decode":
				if arg, ok := call.Call.Args[1].(*ssa.MakeInterface); ok && !dynamic(arg.X.Type(), map[types.Type]bool{}) {
					continue
				}
				safe := false
				for _, use := range uses[decoder] {
					if use.Dominates(block) {
						safe = true
						break
					}
				}
				if !safe {
					report(call.Pos(), "call UseNumber before decoding JSON into interface values")
				}
			}
		}
	}
}

func dynamic(t types.Type, seen map[types.Type]bool) bool {
	if seen[t] {
		return false
	}
	seen[t] = true
	switch v := t.Underlying().(type) {
	case *types.Interface:
		return true
	case *types.Struct:
		for f := range v.Fields() {
			if f.Exported() && dynamic(f.Type(), seen) {
				return true
			}
		}
	case interface{ Elem() types.Type }:
		return dynamic(v.Elem(), seen)
	}
	return false
}
