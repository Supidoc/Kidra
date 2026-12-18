/// <reference path="../pb_data/types.d.ts" />
// Protects the stored files of the attachments library (datasheets, licensed private 3D
// models, ...). The field came from the old `datasheets` collection unprotected, so anyone
// with a file's URL could download it without logging in. A protected file is only served
// with a short-lived file token (POST /api/files/token) of a user who passes the
// collection's viewRule. KiCad's datasheet links go through /kicad-api/v1/datasheets/...
// instead (internal/kicadapi); server-side reads through the filesystem are unaffected.
migrate((app) => {
  const attachments = app.findCollectionByNameOrId("attachments")
  attachments.fields.getByName("file").protected = true
  return app.save(attachments)
}, (app) => {
  const attachments = app.findCollectionByNameOrId("attachments")
  attachments.fields.getByName("file").protected = false
  return app.save(attachments)
})
