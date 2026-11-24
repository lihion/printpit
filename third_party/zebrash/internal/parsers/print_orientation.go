package parsers

import (
	"github.com/printpit/printpit/third_party/zebrash/internal/printers"
)

func NewPrintOrientationParser() *CommandParser {
	const code = "^PO"

	return &CommandParser{
		CommandCode: code,
		Parse: func(command string, printer *printers.VirtualPrinter) (any, error) {
			text := commandText(command, code)

			printer.LabelInverted = (text == "I")

			return nil, nil
		},
	}
}
