KIT_DIR = $(if $(KIT),$(KIT),$(if $(ZON_WS),$(ZON_WS)/zonapp-kit))
.DEFAULT_GOAL := test

.PHONY: test run preview package
test run preview package:
	@if [ -z "$(KIT_DIR)" ]; then \
		echo 'Set ZON_WS to the workspace root or KIT to an extracted kit.' >&2; exit 2; \
	fi
	@if [ ! -f "$(KIT_DIR)/build-app.sh" ] || [ ! -f "$(KIT_DIR)/go/workspace-header/dashboard.svg" ]; then \
		echo 'Refresh the selected kit to Zonapp Kit 1.0.14 or later.' >&2; exit 2; \
	fi
	KIT="$(KIT)" TARGET_ARCH="$(TARGET_ARCH)" bash "$(KIT_DIR)/build-app.sh" $@
