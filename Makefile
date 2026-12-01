LABEL     := com.wamc.resultsparse
BIN       := bin/resultsparse
PREFIX    := $(HOME)/.local/bin
WATCH     ?= $(HOME)/ResultsDrop
LOG_LEVEL ?= info
LOG       := $(HOME)/Library/Logs/resultsparse.log
PLIST     := $(HOME)/Library/LaunchAgents/$(LABEL).plist
DOMAIN    := gui/$(shell id -u)
APP       := build/ResultsNotifier.app
APP_DEST  := $(HOME)/Applications/ResultsNotifier.app
LSREGISTER := /System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister

# bootout+bootstrap instead of `kickstart -k`, which blocks until ThrottleInterval (60s) since the last launch.
# bootout is async; bootstrapping before the old job is gone fails with error 5.
define reload
	@launchctl bootout $(DOMAIN)/$(LABEL) 2>/dev/null || true
	@for i in $$(seq 50); do launchctl print $(DOMAIN)/$(LABEL) >/dev/null 2>&1 || break; sleep 0.1; done
	launchctl bootstrap $(DOMAIN) $(PLIST)
endef

# GOAMD64=v3 targets this Mac's i9 (AVX2/BMI2/FMA); won't run on pre-Haswell Intel.
.PHONY: build notifier test install uninstall restart status logs
build:
	GOOS=darwin GOARCH=amd64 GOAMD64=v3 go build -trimpath -ldflags="-s -w" -o $(BIN) .

# Notifications need a signed .app bundle; ad-hoc signing is enough locally.
notifier:
	rm -rf $(APP) && mkdir -p $(APP)/Contents/MacOS
	cp notifier/Info.plist $(APP)/Contents/
	swiftc -O -target x86_64-apple-macos12 notifier/main.swift -o $(APP)/Contents/MacOS/ResultsNotifier
	codesign --force --sign - $(APP)

test:
	go test -race -count=1 ./...

install: build notifier
	mkdir -p $(PREFIX) $(WATCH) $(dir $(PLIST)) $(dir $(LOG)) $(dir $(APP_DEST))
	install -m 755 $(BIN) $(PREFIX)/resultsparse
	rm -rf $(APP_DEST) && cp -R $(APP) $(APP_DEST)
	@# registers the bundle so macOS can relaunch it when a notification is clicked
	$(LSREGISTER) -f $(APP_DEST)
	@# launched via open so the prompt is attributed to the app; no-op once decided
	@open -W $(APP_DEST) --args -authorize || true
	sed -e 's|@LABEL@|$(LABEL)|' -e 's|@BIN@|$(PREFIX)/resultsparse|' -e 's|@WATCH@|$(WATCH)|' \
	    -e 's|@LOG_LEVEL@|$(LOG_LEVEL)|' -e 's|@LOG@|$(LOG)|g' launchd/resultsparse.plist.tmpl > $(PLIST)
	plutil -lint $(PLIST)
	$(reload)
	@echo "Installed. Drop .xlsx files into $(WATCH); output goes to $(WATCH)/converted"

uninstall:
	-launchctl bootout $(DOMAIN)/$(LABEL)
	rm -f $(PLIST) $(PREFIX)/resultsparse
	rm -rf $(APP_DEST)
	@echo "Removed. $(WATCH) and $(LOG) were left in place."

restart:
	@test -f $(PLIST) || { echo "Not installed; run make install"; exit 1; }
	$(reload)

status:
	launchctl print $(DOMAIN)/$(LABEL) | grep -E 'state|pid|last exit'

logs:
	tail -f $(LOG)
