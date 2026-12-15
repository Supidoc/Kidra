/// <reference path="../pb_data/types.d.ts" />
// Adds the canonical hash (internal/kicad/canon) to symbols and footprints. It is equal
// for two library elements exactly when they describe the same drawing, pins, pads and
// models; sourceHash stays the render hash for previews. The library sync fills it.
migrate((app) => {
  const hashField = (id) => new Field({
    "id": id,
    "name": "canonicalHash",
    "type": "text",
    "autogeneratePattern": "",
    "hidden": false,
    "max": 0,
    "min": 0,
    "pattern": "^([0-9a-f]{64})?$",
    "presentable": false,
    "primaryKey": false,
    "required": false,
    "system": false
  })

  const symbols = app.findCollectionByNameOrId("symbols")
  symbols.fields.add(hashField("text1797000101"))
  app.save(symbols)

  const footprints = app.findCollectionByNameOrId("footprints")
  footprints.fields.add(hashField("text1797000111"))
  return app.save(footprints)
}, (app) => {
  const symbols = app.findCollectionByNameOrId("symbols")
  symbols.fields.removeById("text1797000101")
  app.save(symbols)

  const footprints = app.findCollectionByNameOrId("footprints")
  footprints.fields.removeById("text1797000111")
  return app.save(footprints)
})
