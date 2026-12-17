# Canonical form fixtures

- `kicad<N>/original/`: symbols and footprints from KiCad's official libraries at tag
  `<N>.0.0`. Symbols come from https://gitlab.com/kicad/libraries/kicad-symbols
  (`Device`: R, C_Small; `Amplifier_Operational`: LM2904 and the derived LM358).
  Footprints come from https://gitlab.com/kicad/libraries/kicad-footprints
  (`Resistor_SMD.pretty/R_0603_1608Metric`, `Package_TO_SOT_SMD.pretty/SOT-23-5`).
  The KiCad 6 footprints still use the KiCad 5 `module` syntax.
- `kicad<N>/upgraded/`: the same files after `kicad-cli sym upgrade --force` and
  `kicad-cli fp upgrade --force` with KiCad 10.0.8.
- `kicad9/upgraded-twice/`: the upgraded footprints upgraded once more.

The KiCad libraries are licensed under CC-BY-SA 4.0 with the KiCad libraries exception;
see https://www.kicad.org/libraries/license/.
- `demorgan/original/power.kicad_sym`: a KiCad 6 power symbol with a De Morgan body
  style (unit `PWR_1_2`); `demorgan/upgraded/` holds it after `kicad-cli sym upgrade
  --force` with KiCad 10.0.8, which adds `(body_styles demorgan)`.
