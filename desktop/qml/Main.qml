import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import "Controls"
import "Drawers"
import "Pages"
import "Theme"

ApplicationWindow {
    id: window
    objectName: "mainWindow"
    visible: true
    width: 360
    height: 720
    minimumWidth: 340
    minimumHeight: 620
    title: "Kikimora"
    color: KikimoraTheme.background

    // The tunnel card is a Rectangle with a MouseArea, so its accessible press
    // action needs a real handler: without one the action exists and does
    // nothing. Both paths open the same drawer in the same state.
    function openProfileDrawer() {
        profileDrawer.profileName = Core.activeProfile.length > 0
                ? Core.activeProfile : "default"
        profileDrawer.roles = Core.roles
        profileDrawer.open()
    }

    // 09G-W2.6: operation-local feedback of the profile switch. The global
    // last-command strings stay diagnostics-only.
    property string profileSwitchRequestId: ""
    property string profileSwitchError: ""

    Connections {
        target: Core
        function onCommandFinished(requestId, method, ok, message, fieldErrors) {
            if (window.profileSwitchRequestId.length === 0
                    || requestId !== window.profileSwitchRequestId) return
            window.profileSwitchRequestId = ""
            window.profileSwitchError = ok ? "" : (message.length > 0
                    ? message : "Ядро отклонило смену профиля.")
        }
    }

    onClosing: function(close) {
        if (Desktop.trayAvailable && !Desktop.quitting) {
            close.accepted = false
            window.hide()
        } else if (!Desktop.quitting) {
            Desktop.quit()
        }
    }

    property int selectedTab: 0

    ColumnLayout {
        anchors.fill: parent
        spacing: 0

        // Quiet utility header: underlay on the left, aggregate state on the right.
        // The large connect control below remains the visual focal point.
        Item {
            Layout.fillWidth: true
            Layout.minimumHeight: 48
            Layout.preferredHeight: 48
            Layout.maximumHeight: 48

            RowLayout {
                anchors.fill: parent
                anchors.leftMargin: 18
                anchors.rightMargin: 18
                spacing: 10

                Text {
                    objectName: "headerUnderlay"
                    Layout.fillWidth: true
                    text: Core.underlaySummary
                    color: KikimoraTheme.textSecondary
                    font.pixelSize: 11
                    elide: Text.ElideRight
                    verticalAlignment: Text.AlignVCenter
                }

                KTag {
                    objectName: "simulatedTag"
                    visible: Core.simulated
                    text: "SIMULATED"
                    tagColor: KikimoraTheme.warning
                }

                Text {
                    id: coreStatus
                    objectName: "coreStatus"

                    property int failedRoles: {
                        var tick = Core.revision
                        var count = 0
                        for (var i = 0; i < Core.roles.rowCount(); ++i) {
                            var state = Core.roles.get(i).state
                            if (state === "Failed" || state === "Error")
                                count++
                        }
                        return count
                    }

                    // The backend never returns "Protected" while managed
                    // route authority is lost, so this label cannot claim
                    // protection from the aggregate alone.
                    text: Core.aggregateStateText.length > 0
                          ? Core.aggregateStateText
                            + (failedRoles > 0
                               ? " · " + failedRoles + " из " + Core.roles.rowCount() + " не поднялась"
                               : "")
                          : Core.coreState

                    color: (Core.managedMode && !Core.routeAuthorityReady)
                               || Core.aggregateState === "Degraded"
                               || Core.aggregateState === "Recovering"
                               || Core.aggregateState === "PartiallyReady" ? KikimoraTheme.warning
                           : Core.aggregateState === "Failed" ? KikimoraTheme.error
                           : Core.aggregateState === "Ready" ? KikimoraTheme.accentPrimary
                           : KikimoraTheme.textSecondary
                    font.pixelSize: 11
                    font.weight: Font.Medium
                    horizontalAlignment: Text.AlignRight
                }
            }
        }

        // Fail-closed safety banners (roadmap §10.2). 09G-W1.4: an
        // Unavailable core is a typed transport problem and must never be
        // called API-incompatible; API incompatibility appears only when the
        // core state itself is Incompatible. Fingerprints stay in
        // diagnostics only.
        KBanner {
            objectName: "coreIncompatibleBanner"
            Layout.fillWidth: true
            visible: Core.coreState === "Incompatible"
            tone: "warning"
            text: "Ядро несовместимо по API: команды заблокированы"
                  + (Core.lastCommandError.length > 0 ? " — " + Core.lastCommandError : "")
        }

        KBanner {
            objectName: "coreUnavailableBanner"
            Layout.fillWidth: true
            visible: Core.coreState === "Unavailable"
            tone: "warning"
            text: {
                if (Core.connectionProblem === "access-denied")
                    return "Для управления Kikimora нужна авторизация этого рабочего стола."
                if (Core.connectionProblem === "server-missing"
                    || Core.connectionProblem === "connection-refused")
                    return "Ядро Kikimora не запущено или недоступно."
                return "Не удалось связаться с ядром Kikimora"
                       + (Core.lastCommandError.length > 0 ? ": " + Core.lastCommandError : "")
            }
        }

        KButton {
            objectName: "initializeKikimoraButton"
            Layout.fillWidth: true
            visible: Core.coreState === "Unavailable"
                     && (Core.connectionProblem === "access-denied"
                         || ((Core.connectionProblem === "server-missing"
                              || Core.connectionProblem === "connection-refused")
                             && Qt.platform.os === "linux"))
            text: "Инициализировать Kikimora"
            onClicked: Desktop.initializeKikimora()
        }

        KBanner {
            objectName: "routeAuthorityBanner"
            Layout.fillWidth: true
            visible: Core.modeTransition !== "none"
                     || (Core.managedMode && !Core.routeAuthorityReady)
            tone: "warning"
            text: {
                if (Core.modeTransition !== "none")
                    return "Идёт переключение режима ядра (" + Core.modeTransition
                           + "): обычные изменения заблокированы до завершения"
                return "Управление маршрутизацией недоступно"
                       + (Core.routeAuthorityError.length > 0 ? ": " + Core.routeAuthorityError : "")
                       + ". Защищённым соединение считать нельзя; подключение можно снять."
            }
        }

        StackLayout {
            objectName: "contentStack"
            Layout.fillWidth: true
            Layout.fillHeight: true
            currentIndex: window.selectedTab

            Item {
                ColumnLayout {
                    anchors.fill: parent
                    spacing: 0

                    Item {
                        Layout.fillWidth: true
                        Layout.minimumHeight: 250
                        Layout.preferredHeight: 250
                        Layout.maximumHeight: 250

                        KConnectControl {
                            objectName: "connectArea"
                            anchors.fill: parent
                            stateText: Core.aggregateStateText
                            actionText: Core.aggregateActionText
                            onActivated: Core.toggleAll()
                        }

                        // FakeCore-only affordance used by the deterministic UI suite.
                        // It stays out of the production hierarchy instead of becoming
                        // a permanent card between the connect ring and the role sheet.
                        KButton {
                            id: nextDemoButton
                            objectName: "nextDemoButton"
                            visible: Core.simulated
                            anchors.right: parent.right
                            anchors.top: parent.top
                            anchors.rightMargin: 14
                            anchors.topMargin: 4
                            implicitWidth: 68
                            implicitHeight: 30
                            text: "Demo"
                            onClicked: Core.nextDemoScenario()
                        }
                    }

                    // The active profile becomes the Amnezia-like lower sheet: one
                    // large context title, compact role rows and the add action.
                    Rectangle {
                        id: homeRoleSheet
                        Layout.fillWidth: true
                        Layout.fillHeight: true
                        Layout.minimumHeight: 250
                        radius: KikimoraTheme.radiusLarge
                        color: KikimoraTheme.surface

                        ColumnLayout {
                            anchors.fill: parent
                            anchors.leftMargin: 14
                            anchors.rightMargin: 14
                            anchors.topMargin: 10
                            anchors.bottomMargin: 12
                            spacing: 9

                            Rectangle {
                                Layout.alignment: Qt.AlignHCenter
                                Layout.preferredWidth: 38
                                Layout.preferredHeight: 4
                                radius: 2
                                color: KikimoraTheme.border
                            }

                            RowLayout {
                                Layout.fillWidth: true
                                spacing: 10
                                KComboBox {
                                    objectName: "profileSelector"
                                    comboObjectName: "profileCombo"
                                    Layout.fillWidth: true
                                    Layout.preferredHeight: 44
                                    titleMode: true
                                    label: "Профиль"
                                    model: Core.profiles
                                    // 09G-W2.6: the selector stays on the
                                    // core-confirmed value until the switch
                                    // completes; it is disabled while the
                                    // request is in flight.
                                    // 09G-W4.8: one user selection is ONE core
                                    // operation. While the composition transition
                                    // is active the selector is disabled: the core
                                    // rejects every other policy mutation and the
                                    // pending switch owns the decision.
                                    enabled: Core.safeToMutate
                                             && !Core.compositionTransitionActive
                                             && window.profileSwitchRequestId.length === 0
                                    currentIndex: Math.max(0, Core.profiles.indexOf(Core.activeProfile))
                                    onActivated: function(index) {
                                        window.profileSwitchRequestId =
                                                Core.setActiveProfile(String(Core.profiles[index]))
                                    }
                                }
                                KButton {
                                    objectName: "createProfileButton"
                                    text: "+"
                                    accessibleText: "Создать профиль"
                                    Layout.preferredWidth: 46
                                    Layout.preferredHeight: 42
                                    enabled: Core.safeToMutate
                                    onClicked: createProfileDialog.open()
                                }
                            }
                            // 09G-W4.8: the live switch progress. The core
                            // publishes the non-secret from/to names, so the
                            // operator sees which way the switch is going
                            // instead of a frozen selector.
                            Text {
                                objectName: "profileTransitionBanner"
                                Layout.fillWidth: true
                                visible: Core.compositionTransitionActive
                                text: "Переключение профиля "
                                      + (Core.profileTransitionFrom.length > 0
                                         ? Core.profileTransitionFrom : Core.activeProfile)
                                      + " → "
                                      + (Core.profileTransitionTo.length > 0
                                         ? Core.profileTransitionTo : "…")
                                      + "…"
                                color: KikimoraTheme.textSecondary
                                font.pixelSize: 12
                                wrapMode: Text.WordWrap
                            }
                            Text {
                                objectName: "profileSwitchError"
                                Layout.fillWidth: true
                                visible: window.profileSwitchError.length > 0
                                text: window.profileSwitchError
                                color: KikimoraTheme.error
                                font.pixelSize: 12
                                wrapMode: Text.WordWrap
                            }
                            Text {
                                Layout.fillWidth: true
                                text: "VPN-роли"
                                color: KikimoraTheme.textSecondary
                                font.pixelSize: 12
                            }

                            ListView {
                                id: roleList
                                objectName: "roleList"
                                Layout.fillWidth: true
                                Layout.fillHeight: true
                                spacing: 8
                                clip: true

                                property var visibleSourceRows: []
                                // Roles only: the default-route row is appended to the model,
                                // so the empty-profile hint must not count it.
                                readonly property int roleCount: visibleSourceRows.length

                                function refreshVisibleRoles() {
                                    const filtered = []
                                    for (let i = 0; i < Core.roles.rowCount(); ++i) {
                                        const role = Core.roles.get(i)
                                        if (!role || !role.label) continue
                                        // 09G-W2.5: membership by stable id.
                                        const membership = Core.profilesForRole(String(role.roleId)) || []
                                        // The core currently does not publish membership for
                                        // every role on startup. Unknown roles remain visible.
                                        if (membership.length > 0 &&
                                            membership.indexOf(Core.activeProfile) === -1)
                                            continue
                                        filtered.push(i)
                                    }
                                    // Stable delegate identity across state updates: reassigning
                                    // the entire model on *every* snapshot destroys rows while
                                    // users/tests still interact with them.
                                    if (filtered.join(",") !== visibleSourceRows.join(","))
                                        visibleSourceRows = filtered
                                }

                                Component.onCompleted: refreshVisibleRoles()
                                Connections {
                                    target: Core
                                    function onSnapshotChanged() { roleList.refreshVisibleRoles() }
                                }

                                // The last row of every profile list is the default-route
                                // rule: a rule about the roles above, not another tunnel.
                                model: visibleSourceRows.concat([-1])

                                function visibleRoleLabels() {
                                    const tick = Core.revision
                                    const labels = []
                                    for (let i = 0; i < visibleSourceRows.length; ++i) {
                                        const role = Core.roles.get(visibleSourceRows[i])
                                        if (role && role.label)
                                            labels.push(String(role.label))
                                    }
                                    return labels
                                }

                                // 09G-W4.8: the default-route preference stores the
                                // STABLE role id, never the display label, and the
                                // connected subset is what the active profile may use.
                                function visibleRoleIds() {
                                    const tick = Core.revision
                                    const ids = []
                                    for (let i = 0; i < visibleSourceRows.length; ++i) {
                                        const role = Core.roles.get(visibleSourceRows[i])
                                        if (role && role.roleId)
                                            ids.push(String(role.roleId))
                                    }
                                    return ids
                                }

                                function connectedRoleIds() {
                                    const tick = Core.revision
                                    const ids = []
                                    for (let i = 0; i < visibleSourceRows.length; ++i) {
                                        const role = Core.roles.get(visibleSourceRows[i])
                                        if (!role || !role.roleId) continue
                                        const state = String(role.state || "")
                                        if (state !== "Stopped" && state !== "Failed")
                                            ids.push(String(role.roleId))
                                    }
                                    return ids
                                }

                                delegate: Item {
                                    id: roleDelegate
                                    required property var modelData
                                    readonly property int sourceIndex: Number(modelData)
                                    readonly property var snapshot: {
                                        const revision = Core.revision
                                        return sourceIndex >= 0 ? Core.roles.get(sourceIndex) : null
                                    }
                                    width: ListView.view.width
                                    height: sourceIndex < 0 ? 64 : 70

                                    // The last model entry is the default-route row: no role
                                    // row is created for it, so the list keeps exactly one
                                    // row per real role.
                                    Loader {
                                        anchors.fill: parent
                                        active: roleDelegate.sourceIndex >= 0
                                        sourceComponent: Component {
                                            KRoleSummaryRow {
                                                anchors.fill: parent
                                                label: String(roleDelegate.snapshot.label || "")
                                                protocol: String(roleDelegate.snapshot.protocol || "")
                                                server: String(roleDelegate.snapshot.server || "")
                                                state: String(roleDelegate.snapshot.state || "")
                                                stateText: String(roleDelegate.snapshot.stateText || "")
                                                onOpenRequested: {
                                                    // 09G-W2.5: the drawer is addressed by the stable role
                                                    // id and re-resolves its live data itself.
                                                    roleDrawer.roleId = String(roleDelegate.snapshot.roleId || "")
                                                    roleDrawer.open()
                                                }
                                            }
                                        }
                                    }

                                    // Closes the list: where traffic no role claims goes,
                                    // chosen from this profile's real roles only.
                                    KDefaultRouteRow {
                                        id: defaultRouteRow
                                        anchors.fill: parent
                                        visible: roleDelegate.sourceIndex < 0
                                        roleLabels: roleList.visibleRoleLabels()
                                        // 09G-W4.8: the row edits the
                                        // CONFIGURED preference of this
                                        // profile, not the global effective
                                        // owner. Both values are NOTIFY-backed
                                        // properties: a QML binding over an
                                        // invokable is evaluated once and would
                                        // never follow a later snapshot.
                                        roleIds: Core.activeProfileRoleIds
                                        profile: Core.activeProfile
                                        connectedRoleIds: Core.activeProfileConnectedRoleIds
                                        mode: Core.activeProfileDefault
                                        mutationAllowed: Core.safeToMutate
                                        onModeSelected: function(mode) {
                                            // 09G-W2.6/W4.8: the row owns its
                                            // pending/error state and the
                                            // displayed preference stays the
                                            // core-confirmed value.
                                            defaultRouteRow.pendingRequestId =
                                                    Core.setProfileDefault(Core.activeProfile, mode)
                                        }
                                    }
                                }
                            }

                            Text {
                                Layout.fillWidth: true
                                visible: roleList.roleCount === 0
                                text: "У этого профиля пока нет ролей. Добавьте туннель кнопкой ниже."
                                wrapMode: Text.WordWrap
                                color: KikimoraTheme.textSecondary
                                font.pixelSize: 12
                            }

                            Rectangle {
                                objectName: "openTunnelWizardButton"
                                Layout.fillWidth: true
                                Layout.minimumHeight: 52
                                Layout.preferredHeight: 52
                                Layout.maximumHeight: 52
                                radius: KikimoraTheme.radiusSmall
                                color: addTunnelMouse.containsMouse
                                       ? KikimoraTheme.surfaceHover
                                       : KikimoraTheme.surfaceRaised
                                Accessible.role: Accessible.Button
                                Accessible.name: "Добавить туннель"
                                Accessible.onPressAction: window.openProfileDrawer()

                                Text {
                                    anchors.centerIn: parent
                                    text: "+"
                                    color: KikimoraTheme.textSecondary
                                    font.pixelSize: 28
                                    font.weight: Font.Light
                                }

                                MouseArea {
                                    id: addTunnelMouse
                                    objectName: "openProfileDrawerArea"
                                    anchors.fill: parent
                                    hoverEnabled: true
                                    cursorShape: Qt.PointingHandCursor
                                    onClicked: window.openProfileDrawer()
                                }
                            }
                        }
                    }
                }
            }


                        Item {
                            id: settingsPage
                            objectName: "settingsPage"
                            property string titleText: "Settings"
                            property bool diagnosticsExpanded: false
                            Flickable {
                                anchors.fill: parent
                                contentHeight: settingsColumn.implicitHeight + 28
                                clip: true
                                ColumnLayout {
                                    id: settingsColumn
                                    x: 14
                                    width: parent.width - 28

                                    KCard {
                                        objectName: "simulatedMarker"
                                        Layout.fillWidth: true
                                        visible: Core.simulated
                                        RowLayout {
                                            Layout.fillWidth: true
                                            spacing: 10
                                            KTag {
                                                text: "SIMULATED"
                                                tagColor: KikimoraTheme.warning
                                            }
                                            Text {
                                                Layout.fillWidth: true
                                                text: Core.simulated
                                                      ? "This build is not protecting this host. No VPN traffic is routed."
                                                      : ""
                                                color: KikimoraTheme.textSecondary
                                                font.pixelSize: 12
                                                wrapMode: Text.WordWrap
                                            }
                                        }
                                    }

                                    KCard {
                                        Layout.fillWidth: true
                                        KSectionHeader { text: "Оформление" }
                                        KSwitch {
                                            objectName: "darkThemeSwitch"
                                            Layout.fillWidth: true
                                            label: "Тёмная тема"
                                            checked: ThemeManager.dark
                                            onToggled: function(checked) { ThemeManager.setDark(checked) }
                                        }

                                        KSwitch {
                                            objectName: "reduceMotionSwitch"
                                            Layout.fillWidth: true
                                            label: "Уменьшить анимации"
                                            checked: !KikimoraTheme.motionEnabled
                                            onToggled: function(checked) { KikimoraTheme.motionEnabled = !checked }
                                        }
                                    }

                                    KCard {
                                        Layout.fillWidth: true
                                        KSectionHeader { text: "Рабочий стол" }

                                KSectionHeader { text: "Запуск с системой" }

                                Text {
                                    Layout.fillWidth: true
                                    text: "Окно закрывается в трей; автозапуск стартует приложение сразу в трее."
                                    color: KikimoraTheme.textSecondary
                                    font.pixelSize: 12
                                    wrapMode: Text.WordWrap
                                }

                                KButton {
                                    objectName: "autostartToggle"
                                    text: Desktop.autostartEnabled ? "Автозапуск: включён" : "Автозапуск: выключен"
                                    onClicked: Desktop.setAutostartEnabled(!Desktop.autostartEnabled)
                                }

                                Text {
                                    objectName: "autostartTarget"
                                    Layout.fillWidth: true
                                    text: Desktop.autostartTarget
                                    visible: text.length > 0
                                    color: KikimoraTheme.textSecondary
                                    font.pixelSize: 11
                                    wrapMode: Text.WrapAnywhere
                                }
                                        KInfoRow {
                                            label: "Значок в трее"
                                            value: Desktop.trayAvailable ? "доступен" : "недоступен"
                                        }
                                        RowLayout {
                                            Layout.fillWidth: true
                                            spacing: 10
                                            KButton {
                                                objectName: "settingsShowButton"
                                                Layout.fillWidth: true
                                                text: "Показать окно"
                                                onClicked: Desktop.showWindow()
                                            }
                                            KButton {
                                                objectName: "settingsHideButton"
                                                Layout.fillWidth: true
                                                text: "Скрыть окно"
                                                onClicked: Desktop.hideWindow()
                                            }
                                        }
                                    }

                                    KButton {
                                        objectName: "settingsDiagnosticsToggle"
                                        Layout.fillWidth: true
                                        text: settingsPage.diagnosticsExpanded
                                              ? "Скрыть диагностику" : "Показать диагностику"
                                        onClicked: {
                                            settingsPage.diagnosticsExpanded = !settingsPage.diagnosticsExpanded
                                            if (settingsPage.diagnosticsExpanded) Core.refreshDiagnostics()
                                        }
                                    }

                                    KCard {
                                        objectName: "settingsDiagnostics"
                                        Layout.fillWidth: true
                                        visible: settingsPage.diagnosticsExpanded
                                        KSectionHeader { text: "Диагностика" }
                                        KInfoRow { label: "Backend"; value: Core.backendKind }
                                        KInfoRow { label: "Platform"; value: Core.platformName }
                                        KInfoRow { label: "Core state"; value: Core.coreState }
                                        KInfoRow {
                                            label: "HiDPI"
                                            value: "Qt · device pixel ratio " + Screen.devicePixelRatio.toFixed(2)
                                        }
                                        KInfoRow { label: "Revision"; value: String(Core.revision) }
                                        KInfoRow { label: "Leshy"; value: Core.leshySupported ? "supported" : "unsupported" }
                                        KInfoRow { label: "Profile"; value: Core.activeProfile }
                                        KInfoRow { label: "Profiles"; value: Core.profiles.join(", ") }
                                        KInfoRow { label: "Aggregate"; value: Core.aggregateStateText }
                                        KInfoRow { label: "Underlay"; value: Core.underlaySummary }
                                        KInfoRow {
                                            label: "Last command error"
                                            value: Core.lastCommandError.length > 0 ? Core.lastCommandError : "—"
                                        }

                                        KSectionHeader { text: "Ядро" }
                                        KInfoRow {
                                            label: "Версия ядра"
                                            value: Core.diagnostics.core_version !== undefined ? String(Core.diagnostics.core_version) : "—"
                                        }
                                        KInfoRow {
                                            label: "Версия API"
                                            value: Core.diagnostics.protocol_version !== undefined ? String(Core.diagnostics.protocol_version) : "—"
                                        }
                                        KInfoRow {
                                            label: "Платформа ядра"
                                            value: Core.diagnostics.platform !== undefined ? String(Core.diagnostics.platform) : "—"
                                        }
                                        KInfoRow {
                                            label: "Сокет"
                                            value: Core.diagnostics.socket_path !== undefined ? String(Core.diagnostics.socket_path) : "—"
                                        }
                                        KInfoRow {
                                            label: "Статус desired-state"
                                            value: Core.diagnostics.desired_state_status !== undefined && Core.diagnostics.desired_state_status.length > 0
                                                   ? String(Core.diagnostics.desired_state_status) : "—"
                                        }
                                        KInfoRow {
                                            label: "Владельцы интерфейсов"
                                            value: {
                                                const owners = Core.diagnostics.managed_interfaces
                                                if (!owners || owners.length === 0) return "—"
                                                const keys = Object.keys(owners)
                                                // The core publishes {present, managed} objects,
                                                // not strings: format the fields explicitly so a
                                                // real core never renders as [object Object].
                                                return keys.map(function(k) {
                                                    const state = owners[k]
                                                    if (state === null || typeof state !== "object")
                                                        return k + ": " + String(state)
                                                    const present = state.present === true ? "present=yes" : "present=no"
                                                    const managed = state.managed === true ? "NetworkManager=managed" : "NetworkManager=unmanaged"
                                                    return k + ": " + present + " · " + managed
                                                }).join(", ")
                                            }
                                        }

                                        KSectionHeader { text: "Наблюдатели" }
                                        KInfoRow {
                                            label: "netlink"
                                            value: Core.observers.netlink_healthy === true
                                                   ? "healthy"
                                                   : "unhealthy · " + (Core.observers.netlink_last_error || "—")
                                            valueColor: Core.observers.netlink_healthy === true
                                                        ? KikimoraTheme.textPrimary : KikimoraTheme.warning
                                        }
                                        KInfoRow {
                                            label: "underlay-converger"
                                            value: Core.observers.underlay_converger_healthy === true
                                                   ? "healthy"
                                                   : "unhealthy · " + (Core.observers.converger_last_error || "—")
                                            valueColor: Core.observers.underlay_converger_healthy === true
                                                        ? KikimoraTheme.textPrimary : KikimoraTheme.warning
                                        }
                                        KInfoRow {
                                            label: "sleep"
                                            value: Core.observers.sleep_healthy === true
                                                   ? "healthy"
                                                   : "unhealthy · " + (Core.observers.sleep_last_error || "—")
                                            valueColor: Core.observers.sleep_healthy === true
                                                        ? KikimoraTheme.textPrimary : KikimoraTheme.warning
                                        }
                                        KInfoRow {
                                            label: "NetworkManager"
                                            value: Core.observers.networkmanager_healthy === true
                                                   ? "healthy"
                                                   : "unhealthy · " + (Core.observers.networkmanager_last_error || "—")
                                            valueColor: Core.observers.networkmanager_healthy === true
                                                        ? KikimoraTheme.textPrimary : KikimoraTheme.warning
                                        }

                                        KButton {
                                            objectName: "fullDiagnosticsButton"
                                            Layout.fillWidth: true
                                            text: "Полная диагностика"
                                            onClicked: fullDiagnosticsDrawer.open()
                                        }
                                    }

                                    Item { Layout.fillHeight: true }
                                }
                            }
                        }
        }

        KBottomNav {
            objectName: "bottomNav"
            items: [
                { label: "\u0413\u043b\u0430\u0432\u043d\u0430\u044f", iconName: "home" },
                { label: "\u041d\u0430\u0441\u0442\u0440\u043e\u0439\u043a\u0438", iconName: "settings" }
            ]
            selectedTab: window.selectedTab
            onTabSelected: function(index) { window.selectedTab = index }
        }
    }

    // Creating a profile is a small modal sheet. A profile is an explicit set of roles, so
    // the new one starts with exactly the roles ticked here (empty when none) and is never
    // cloned from the active one. Saving does not switch to it: the operator asked for a
    // profile, not for a context change.
    Popup {
        id: createProfileDialog
        objectName: "createProfileDialog"
        parent: Overlay.overlay
        x: parent ? (parent.width - width) / 2 : 0
        y: parent ? (parent.height - height) / 2 : 0
        width: Math.min(window.width - 40, 340)
        modal: true
        focus: true
        padding: 18
        closePolicy: busy ? Popup.NoAutoClose : Popup.CloseOnEscape

        property bool busy: false
        property string errorText: ""
        property var selectedRoles: ({})

        function roleIdLabels() {
            const rev = Core.revision
            const out = []
            for (let i = 0; i < Core.roles.rowCount(); ++i) {
                const role = Core.roles.get(i)
                if (role && role.roleId) out.push({roleId: String(role.roleId), label: String(role.label)})
            }
            return out
        }

        function validateName(name) {
            if (name.length === 0)
                return "Введите название профиля."
            if (!/^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$/.test(name))
                return "Латиница, цифры, точка, дефис или подчёркивание; первым — буква или цифра."
            if (Core.profiles.indexOf(name) !== -1)
                return "Профиль с таким названием уже есть."
            return ""
        }

        function isRoleSelected(label) {
            return selectedRoles[label] === true
        }

        function toggleRole(label) {
            const next = Object.assign({}, selectedRoles)
            if (next[label]) delete next[label]
            else next[label] = true
            selectedRoles = next
        }

        function selectedRoleNames() {
            const names = []
            for (const label in selectedRoles)
                if (selectedRoles[label]) names.push(label)
            return names
        }

        function submit() {
            if (busy)
                return
            const name = profileNameInput.text.trim()
            const problem = validateName(name)
            errorText = problem
            if (problem.length > 0) {
                profileNameInput.forceActiveFocus()
                return
            }
            // 09G-W2.3: the answer arrives through commandFinished for THIS
            // request id; the sheet must not close before the core has
            // actually registered the profile.
            busy = true
            pendingRequestId = Core.createProfile(name, selectedRoleNames())
        }

        onOpened: {
            busy = false
            errorText = ""
            selectedRoles = ({})
            profileNameInput.text = ""
            profileNameInput.forceActiveFocus()
        }

        // 09G-W2.3: operation-local completion — only THIS dialog's request id
        // is handled here; the global last-command strings stay diagnostics-only.
        property string pendingRequestId: ""
        Connections {
            target: Core
            function onCommandFinished(requestId, method, ok, message, fieldErrors) {
                if (requestId.length === 0 || requestId !== createProfileDialog.pendingRequestId) return
                createProfileDialog.pendingRequestId = ""
                createProfileDialog.busy = false
                if (ok) {
                    // No automatic switch: the profile exists, the current context stays.
                    createProfileDialog.close()
                    return
                }
                createProfileDialog.errorText = message.length > 0
                        ? message : "Ядро отклонило название профиля."
            }
        }

        background: Rectangle {
            radius: KikimoraTheme.radiusLarge
            color: KikimoraTheme.surface
            border.width: 1
            border.color: KikimoraTheme.borderSoft
        }

        contentItem: ColumnLayout {
            spacing: 12

            Text {
                Layout.fillWidth: true
                text: "Новый профиль"
                color: KikimoraTheme.textPrimary
                font.pixelSize: 18
                font.weight: Font.DemiBold
            }

            Text {
                Layout.fillWidth: true
                text: "Профиль — это набор ролей; одна роль может входить в несколько профилей."
                color: KikimoraTheme.textSecondary
                font.pixelSize: 11
                wrapMode: Text.WordWrap
            }

            TextField {
                id: profileNameInput
                objectName: "profileNameInput"
                Accessible.name: "Название профиля"
                Layout.fillWidth: true
                Layout.preferredHeight: 44
                enabled: !createProfileDialog.busy
                placeholderText: "Название профиля"
                placeholderTextColor: KikimoraTheme.textMuted
                maximumLength: 64
                selectByMouse: true
                leftPadding: 12
                rightPadding: 12
                color: KikimoraTheme.textPrimary
                selectionColor: KikimoraTheme.accent
                font.pixelSize: 14
                onTextChanged: createProfileDialog.errorText = ""
                onAccepted: createProfileDialog.submit()
                background: Rectangle {
                    radius: KikimoraTheme.radiusSmall
                    color: KikimoraTheme.surfaceRaised
                    border.width: createProfileDialog.errorText.length > 0
                                  || profileNameInput.activeFocus ? 2 : 1
                    border.color: createProfileDialog.errorText.length > 0
                                  ? KikimoraTheme.error
                                  : profileNameInput.activeFocus ? KikimoraTheme.accent
                                                                 : KikimoraTheme.borderSoft
                }
            }

            Text {
                Layout.fillWidth: true
                text: "Роли в профиле"
                color: KikimoraTheme.textSecondary
                font.pixelSize: 11
            }

            Flickable {
                Layout.fillWidth: true
                Layout.preferredHeight: Math.min(roleChoices.implicitHeight, 136)
                contentHeight: roleChoices.implicitHeight
                clip: true
                boundsBehavior: Flickable.StopAtBounds

                Column {
                    id: roleChoices
                    width: parent.width
                    spacing: 2
                    Repeater {
                        // 09G-W2.5: the options carry the stable role id (the
                        // membership set is addressed by id); the label is the
                        // display text.
                        model: createProfileDialog.roleIdLabels()
                        delegate: KCheckRow {
                            objectName: "profileRoleOption"
                            width: roleChoices.width
                            label: String(modelData.label)
                            checked: createProfileDialog.isRoleSelected(String(modelData.roleId))
                            onToggled: function(checked) { createProfileDialog.toggleRole(String(modelData.roleId)) }
                        }
                    }
                }
            }

            Text {
                Layout.fillWidth: true
                visible: Core.roleLabels.length === 0
                text: "Ролей пока нет: профиль создастся пустым."
                color: KikimoraTheme.textSecondary
                font.pixelSize: 11
                wrapMode: Text.WordWrap
            }

            Text {
                objectName: "createProfileStatus"
                Layout.fillWidth: true
                visible: text.length > 0
                wrapMode: Text.WordWrap
                color: createProfileDialog.errorText.length > 0
                       ? KikimoraTheme.error : KikimoraTheme.textSecondary
                font.pixelSize: 11
                text: createProfileDialog.errorText.length > 0
                      ? createProfileDialog.errorText
                      : "Можно выбрать несколько ролей; без выбора профиль создастся пустым."
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 8

                KButton {
                    objectName: "createProfileCancel"
                    Layout.fillWidth: true
                    text: "Отмена"
                    enabled: !createProfileDialog.busy
                    onClicked: createProfileDialog.close()
                }

                KButton {
                    objectName: "createProfileSubmit"
                    Layout.fillWidth: true
                    primary: true
                    text: createProfileDialog.busy ? "Создаём…" : "Создать"
                    enabled: !createProfileDialog.busy
                    onClicked: createProfileDialog.submit()
                }
            }
        }
    }

    ProfileDrawer {

        id: profileDrawer

        parent: Overlay.overlay

        roles: Core.roles

        profiles: Core.profiles

        onRoleSelected: function(roleId) {
            // 09G-W2.5: the sheet's role click opens the canonical drawer.
            roleDrawer.roleId = String(roleId || "")
            roleDrawer.open()
        }

    }





    RoleDrawer {
        id: roleDrawer
        parent: Overlay.overlay
        onRoleActionRequested: function(roleId, action) { Core.roleActionByName(roleId, action) }
    }

    KDrawer {
        id: fullDiagnosticsDrawer
        objectName: "fullDiagnosticsDrawer"
        parent: Overlay.overlay

        DiagnosticsPage {
            Layout.fillWidth: true
            Layout.fillHeight: true
        }
    }
}
