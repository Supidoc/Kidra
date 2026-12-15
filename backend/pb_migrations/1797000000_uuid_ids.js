/// <reference path="../pb_data/types.d.ts" />

// UUID v4 ids for every collection (phase A1 of project sharing), converting existing data
// in place, plus the fields project sharing needs on existing collections.
//
// 1. Every record of every base/auth collection (users included, system collections and
//    views excluded) whose id is not yet a UUID v4 gets a new random UUID v4.
// 2. Every relation field is rewritten to the new ids (single relations are plain text,
//    multiple relations JSON arrays), and so are the users' references in PocketBase's
//    auth tables (_authOrigins, _externalAuths, _mfas, _otps). Existing logins end.
// 3. Uploaded files are copied from <collection id>/<old id>/ to <collection id>/<new id>/.
//    The old folders are deleted only after the migration has committed (internal/app,
//    cleanupOldIdFiles), because all pending migrations share one transaction and a
//    rollback can't bring deleted files back. The map old id -> new id stays in the
//    _kidraIdMap table until then.
// 4. Every id field gets min/max 36, the UUID v4 pattern and the same pattern without
//    anchors as autogenerate pattern (PocketBase's generator rejects ^ and $).
// 5. New fields: attachments.contentHash, attachments.redistributable (default false),
//    categories.defaultSymbolLibrary and categories.defaultFootprintLibrary.
//
// Running it on an empty database only does steps 4 and 5.

const UUID_V4 = "[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}";
const UUID_V4_RE = new RegExp("^" + UUID_V4 + "$");
const AUTH_REF_TABLES = ["_authOrigins", "_externalAuths", "_mfas", "_otps"];

migrate((app) => {
  const collections = app
    .findAllCollections("base", "auth")
    .filter((collection) => !collection.system);

  // 1. Map old id -> new id per collection.
  app
    .db()
    .newQuery(
      "CREATE TABLE IF NOT EXISTS {{_kidraIdMap}} (" +
        "[[collectionId]] TEXT NOT NULL, [[oldId]] TEXT NOT NULL, [[newId]] TEXT NOT NULL, " +
        "PRIMARY KEY ([[collectionId]], [[oldId]]))",
    )
    .execute();

  const idMaps = {}; // collection id -> { oldId: newId }
  for (const collection of collections) {
    const rows = arrayOf(new DynamicModel({ id: "" }));
    app.db().newQuery("SELECT [[id]] FROM {{" + collection.name + "}}").all(rows);

    const map = {};
    for (const row of rows) {
      if (UUID_V4_RE.test(row.id)) {
        continue;
      }
      const newId = $security.randomStringByRegex(UUID_V4);
      map[row.id] = newId;
      app
        .db()
        .newQuery(
          "INSERT INTO {{_kidraIdMap}} ([[collectionId]], [[oldId]], [[newId]]) " +
            "VALUES ({:collectionId}, {:oldId}, {:newId})",
        )
        .bind({ collectionId: collection.id, oldId: row.id, newId: newId })
        .execute();
    }
    idMaps[collection.id] = map;
  }

  const mapped = (targetCollectionId, id) => {
    const map = idMaps[targetCollectionId];
    return map && map[id] ? map[id] : id;
  };

  // 2a. Relation fields, while rows still have their old ids.
  for (const collection of collections) {
    for (const field of collection.fields) {
      if (field.type() !== "relation") {
        continue;
      }
      const map = idMaps[field.collectionId];
      if (!map || Object.keys(map).length === 0) {
        continue;
      }

      const rows = arrayOf(new DynamicModel({ id: "", value: "" }));
      app
        .db()
        .newQuery(
          "SELECT [[id]], [[" + field.name + "]] AS [[value]] FROM {{" + collection.name + "}} " +
            "WHERE [[" + field.name + "]] != '' AND [[" + field.name + "]] != '[]'",
        )
        .all(rows);

      for (const row of rows) {
        let next;
        if (field.maxSelect > 1) {
          const ids = JSON.parse(row.value);
          next = JSON.stringify(ids.map((id) => mapped(field.collectionId, id)));
        } else {
          next = mapped(field.collectionId, row.value);
        }
        if (next === row.value) {
          continue;
        }
        app
          .db()
          .newQuery(
            "UPDATE {{" + collection.name + "}} SET [[" + field.name + "]] = {:value} WHERE [[id]] = {:id}",
          )
          .bind({ value: next, id: row.id })
          .execute();
      }
    }
  }

  // 2b. Auth references to records of auth collections (users).
  for (const collection of collections) {
    if (collection.type !== "auth") {
      continue;
    }
    for (const [oldId, newId] of Object.entries(idMaps[collection.id])) {
      for (const table of AUTH_REF_TABLES) {
        app
          .db()
          .newQuery(
            "UPDATE {{" + table + "}} SET [[recordRef]] = {:newId} " +
              "WHERE [[collectionRef]] = {:collectionId} AND [[recordRef]] = {:oldId}",
          )
          .bind({ newId: newId, collectionId: collection.id, oldId: oldId })
          .execute();
      }
    }
  }

  // 2c. The ids themselves.
  for (const collection of collections) {
    for (const [oldId, newId] of Object.entries(idMaps[collection.id])) {
      app
        .db()
        .newQuery("UPDATE {{" + collection.name + "}} SET [[id]] = {:newId} WHERE [[id]] = {:oldId}")
        .bind({ newId: newId, oldId: oldId })
        .execute();
    }
  }

  // 3. Copy uploaded files to the new record folders (old folders: see header).
  const withFiles = collections.filter((collection) =>
    collection.fields.some((field) => field.type() === "file"),
  );
  if (withFiles.some((collection) => Object.keys(idMaps[collection.id]).length > 0)) {
    const fsys = app.newFilesystem();
    try {
      for (const collection of withFiles) {
        for (const [oldId, newId] of Object.entries(idMaps[collection.id])) {
          const oldPrefix = collection.id + "/" + oldId + "/";
          const newPrefix = collection.id + "/" + newId + "/";
          for (const object of fsys.list(oldPrefix)) {
            fsys.copy(object.key, newPrefix + object.key.substring(oldPrefix.length));
          }
        }
      }
    } finally {
      fsys.close();
    }
  }

  // 4. UUID v4 id fields.
  for (const collection of collections) {
    const id = collection.fields.getByName("id");
    id.min = 36;
    id.max = 36;
    id.pattern = "^" + UUID_V4 + "$";
    id.autogeneratePattern = UUID_V4;
    app.save(collection);
  }

  // 5. Fields for project sharing.
  const attachments = app.findCollectionByNameOrId("attachments");
  attachments.fields.add(
    new TextField({ name: "contentHash", max: 64, pattern: "^([0-9a-f]{64})?$" }),
  );
  attachments.fields.add(new BoolField({ name: "redistributable" }));
  app.save(attachments);

  const categories = app.findCollectionByNameOrId("categories");
  categories.fields.add(
    new RelationField({
      name: "defaultSymbolLibrary",
      collectionId: app.findCollectionByNameOrId("symbolLibraries").id,
      maxSelect: 1,
      cascadeDelete: false,
    }),
  );
  categories.fields.add(
    new RelationField({
      name: "defaultFootprintLibrary",
      collectionId: app.findCollectionByNameOrId("footprintLibraries").id,
      maxSelect: 1,
      cascadeDelete: false,
    }),
  );
  app.save(categories);
}, (app) => {
  throw new Error("1797000000_uuid_ids can't be reverted: restore a backup instead");
});
