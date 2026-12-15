package parts

import (
	"github.com/pocketbase/pocketbase"
	"github.com/pocketbase/pocketbase/core"
)

// RegisterHooks keeps derived part fields up to date on save.
func RegisterHooks(app *pocketbase.PocketBase) {
	registerVersionHooks(app)

	// Update the valueRaw field of a part record whenever it is created or updated, if its value is numeric.
	app.OnRecordUpdate("parts").BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetBool("isNumeric") {
			e.Record.Set("valueRaw", RecordValue(e.Record, app))
		}

		return e.Next()
	})

	// Update the valueRaw field of a part record whenever it is created or updated, if its value is numeric.
	app.OnRecordCreate("parts").BindFunc(func(e *core.RecordEvent) error {
		if e.Record.GetBool("isNumeric") {
			e.Record.Set("valueRaw", RecordValue(e.Record, app))
		}

		return e.Next()
	})

}
