// Command lint-money checks the packages that handle payment amounts.
package main

import (
	"github.com/stelfin/stelfin/internal/lint/moneyfloat"
	"golang.org/x/tools/go/analysis/singlechecker"
)

func main() {
	singlechecker.Main(moneyfloat.Analyzer)
}
