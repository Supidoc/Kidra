# IT-04: import into a library KiCad has open (manual)

Run this once for each KiCad release Kidra supports (first for 10.0.8). It checks two things: KiCad's symbol chooser shows a symbol the library writer added, and an unsaved edit in KiCad's Symbol Editor, saved afterwards, overwrites the import. The second result is why the pull dialog asks the member to confirm (`Plan.ConfirmUnsaved`).

The test needs the pull action wired into Kidra (module 7); until then, run the library writer from a small Go program or test that calls `libwriter.Service.Plan` and `Apply` on the repository.

Write down the KiCad version, the date and the result of each step in the pull request that changes the library writer or the supported KiCad version.

## Setup

1. Make a standalone library repository with a symbol library in KiCad order: create `symbols/Test.kicad_sym` with one symbol `A` in the Symbol Editor, save it, commit it on `main`.
2. Add `Test` to KiCad's global symbol library table (Preferences > Manage Symbol Libraries), with the path to `symbols/Test.kicad_sym`.
3. Start Kidra in standalone mode on that repository (`KIDRA_LIBRARY_MODE=standalone`, `KIDRA_LIBRARY_PATH=<repo>`). Set the default symbol library of a category, for example `Regulators`, to `Test`.
4. Have a project with a shared part of that category that is not in the own library yet (MPN `LM317`).

## A. The chooser shows the import

1. Open the schematic editor with any schematic. Don't open the Symbol Editor.
2. In Kidra, pull the part. The dialog shows the target `Test` and the name `LM317`, and asks to confirm that no unsaved edits to `symbols/Test.kicad_sym` are open, because KiCad is running. Confirm and apply.
3. Check: `git log -1` in the repository shows `kidra: import LM317 from <project>`, and `git show --stat HEAD` changes `symbols/Test.kicad_sym` with additions only (plus a new file in `footprints/kidra-imports.pretty` when the footprint wasn't in the library yet).
4. In the schematic editor, open the symbol chooser (Place Symbol). Expected: `Test:LM317` is listed with the project symbol's drawing, and its only fields are Reference and Value = `LM317`.

If the chooser doesn't show it, reload the library (Preferences > Manage Symbol Libraries > OK) and note in the result whether that was needed.

## B. An unsaved edit, saved afterwards, removes the import

1. Reset the repository to the commit before step A.3 (`git reset --hard HEAD~1`) and delete the own part Kidra created, so the pull can run again.
2. Open `Test` in the Symbol Editor and make an edit to symbol `A` (move a pin). Don't save.
3. In Kidra, pull the part again and confirm the dialog. Kidra writes and commits the import.
4. In the Symbol Editor, save the library (Ctrl+S). Answer KiCad's question about the file having changed on disk, if it asks, with the option that keeps the editor's version.
5. Check: `git diff HEAD -- symbols/Test.kicad_sym`. Expected: the diff removes `LM317`, which confirms the warning in the pull dialog. Note in the result whether KiCad asked about the changed file, and what it offered.

## Clean up

Remove `Test` from the global symbol library table and delete the test repository.
