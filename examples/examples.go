// Package examples contains linked Go extensions. Each constructor returns
// a descriptor for an explicit registry. Importing the package installs nothing.
package examples

import (
	"errors"

	ext "github.com/thesyncim/vibedb-ext"
)

var (
	errInput = errors.New("invalid extension arguments")
	errStop  = errors.New("stop table scan")
)

func scalar(name string, n int, result ext.Kind, fn ext.ScalarFuncFunc) ext.ScalarFuncDef {
	return ext.ScalarFuncDef{Name: name, MinArgs: n, MaxArgs: n, Strict: true, Volatility: ext.VolatilityImmutable, ReturnKind: result, Func: fn}
}

func number(arg ext.Arg) (float64, bool) {
	if arg.Kind == ext.KindInt64 {
		return float64(arg.Int64), true
	}
	return arg.Float, arg.Kind == ext.KindFloat64
}

type table struct {
	cols  []ext.TableColumn
	visit func([]byte, func([]ext.Arg) bool) error
}

func (t table) Columns() []ext.TableColumn { return t.cols }
func (t table) Scan(args []ext.Arg, yield func([]ext.Arg) bool) error {
	if len(args) != 1 || args[0].Kind != ext.KindText || yield == nil {
		return errInput
	}
	err := t.visit(args[0].Bytes, yield)
	if err == errStop {
		return nil
	}
	return err
}
func (t table) definition(name string) ext.TableFuncDef {
	return ext.TableFuncDef{Name: name, Columns: t.cols, Func: t}
}
