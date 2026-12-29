KIT_DIR = $(if $(KIT),$(KIT),$(if $(ZON_WS),$(ZON_WS)/zonapp-kit))
.DEFAULT_GOAL := test

.PHONY: test run preview package
test run preview package:
	@if [ -z "$(KIT_DIR)" ]; then \
		echo 'Set ZON_WS to the workspace root or KIT to an extracted kit.' >&2; exit 2; \
	fi
	@if [ ! -f "$(KIT_DIR)/build-app.sh" ] || ! grep -Fqs 'export function workspaceBackDestination' "$(KIT_DIR)/go/workspace-header/header.js"; then \
		echo 'Use a Zonapp Kit that supports workspace launcher Back links.' >&2; exit 2; \
	fi
	@if [ ! -f "$(KIT_DIR)/go/workspace-header/number-field.js" ]; then \
		echo 'Use Zonapp Kit 1.0.38 or later for workspace numeric controls.' >&2; exit 2; \
	fi
	@if ! grep -Fqs 'Operator Audience' "$(KIT_DIR)/go/principal.go"; then \
		echo 'Use Zonapp Kit 1.0.38 or later for scoped operator access.' >&2; exit 2; \
	fi
	KIT="$(KIT)" TARGET_ARCH="$(TARGET_ARCH)" bash "$(KIT_DIR)/build-app.sh" $@
