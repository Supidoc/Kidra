# Symbol library fixtures

`Opamp.kicad_sym` holds LM2904 and the derived LM358 from KiCad's official symbol library
(`Amplifier_Operational`, tag 9.0.0, https://gitlab.com/kicad/libraries/kicad-symbols),
re-saved with `kicad-cli sym upgrade --force` (KiCad 10.0.8). `Opamp.kicad_symdir` is the
same library converted with `kicad-cli sym upgrade --force -o Opamp.kicad_symdir` into an
existing directory: one file per symbol.

The KiCad libraries are licensed under CC-BY-SA 4.0 with the KiCad libraries exception;
see https://www.kicad.org/libraries/license/.
