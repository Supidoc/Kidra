/// <reference path="../pb_data/types.d.ts" />
// Message center (internal/notify): notices the server raises while nobody has Kidra open.
// A notice stands for one problem or event, identified by key (unique per user), so a check
// that runs often updates one notice instead of adding new ones. Only the server writes;
// members can read the notices addressed to them or to everyone, and mark them read through
// the /api/kidra/notifications routes.
migrate((app) => {
  const UUID_V4 = "[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}"
  const users = app.findCollectionByNameOrId("users")

  const collection = new Collection({
    "id": "pbc_1797000200",
    "name": "notifications",
    "type": "base",
    "system": false,
    "listRule": "@request.auth.id != \"\" && (user = \"\" || user = @request.auth.id)",
    "viewRule": "@request.auth.id != \"\" && (user = \"\" || user = @request.auth.id)",
    "createRule": null,
    "updateRule": null,
    "deleteRule": null,
    "fields": [
      {
        "autogeneratePattern": UUID_V4,
        "hidden": false,
        "id": "text3208210256",
        "max": 36,
        "min": 36,
        "name": "id",
        "pattern": "^" + UUID_V4 + "$",
        "presentable": false,
        "primaryKey": true,
        "required": true,
        "system": true,
        "type": "text"
      },
      {
        "autogeneratePattern": "",
        "hidden": false,
        "id": "text1797000201",
        "max": 0,
        "min": 0,
        "name": "key",
        "pattern": "",
        "presentable": false,
        "primaryKey": false,
        "required": true,
        "system": false,
        "type": "text"
      },
      {
        "hidden": false,
        "id": "select1797000202",
        "maxSelect": 1,
        "name": "severity",
        "presentable": false,
        "required": true,
        "system": false,
        "type": "select",
        "values": ["info", "warning", "error"]
      },
      {
        "hidden": false,
        "id": "select1797000203",
        "maxSelect": 1,
        "name": "source",
        "presentable": false,
        "required": true,
        "system": false,
        "type": "select",
        "values": ["library", "parts", "system", "project", "agent"]
      },
      {
        "autogeneratePattern": "",
        "hidden": false,
        "id": "text1797000204",
        "max": 0,
        "min": 0,
        "name": "title",
        "pattern": "",
        "presentable": true,
        "primaryKey": false,
        "required": false,
        "system": false,
        "type": "text"
      },
      {
        "autogeneratePattern": "",
        "hidden": false,
        "id": "text1797000205",
        "max": 10000,
        "min": 0,
        "name": "body",
        "pattern": "",
        "presentable": false,
        "primaryKey": false,
        "required": false,
        "system": false,
        "type": "text"
      },
      {
        "autogeneratePattern": "",
        "hidden": false,
        "id": "text1797000206",
        "max": 0,
        "min": 0,
        "name": "link",
        "pattern": "",
        "presentable": false,
        "primaryKey": false,
        "required": false,
        "system": false,
        "type": "text"
      },
      {
        "cascadeDelete": true,
        "collectionId": users.id,
        "hidden": false,
        "id": "relation1797000207",
        "maxSelect": 1,
        "minSelect": 0,
        "name": "user",
        "presentable": false,
        "required": false,
        "system": false,
        "type": "relation"
      },
      {
        "hidden": false,
        "id": "number1797000208",
        "max": null,
        "min": null,
        "name": "count",
        "onlyInt": true,
        "presentable": false,
        "required": false,
        "system": false,
        "type": "number"
      },
      {
        "hidden": false,
        "id": "date1797000209",
        "max": "",
        "min": "",
        "name": "firstSeen",
        "presentable": false,
        "required": false,
        "system": false,
        "type": "date"
      },
      {
        "hidden": false,
        "id": "date1797000210",
        "max": "",
        "min": "",
        "name": "lastSeen",
        "presentable": false,
        "required": false,
        "system": false,
        "type": "date"
      },
      {
        "hidden": false,
        "id": "date1797000211",
        "max": "",
        "min": "",
        "name": "resolved",
        "presentable": false,
        "required": false,
        "system": false,
        "type": "date"
      },
      {
        "cascadeDelete": false,
        "collectionId": users.id,
        "hidden": false,
        "id": "relation1797000212",
        "maxSelect": 999,
        "minSelect": 0,
        "name": "readBy",
        "presentable": false,
        "required": false,
        "system": false,
        "type": "relation"
      }
    ],
    "indexes": [
      "CREATE UNIQUE INDEX `idx_notifications_key_user` ON `notifications` (`key`, `user`)",
      "CREATE INDEX `idx_notifications_lastSeen` ON `notifications` (`lastSeen`)"
    ]
  })

  return app.save(collection)
}, (app) => {
  return app.delete(app.findCollectionByNameOrId("notifications"))
})
