import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import "../Theme"

// Full role field surface (plan U5): driver/protocol, endpoint, interface,
// underlay, Leshy publication, parking, recovery and validation truth, plus the
// core-reported per-role actions. Values come from the core snapshot only; the
// drawer never infers state.
ColumnLayout {
    id: root
    property int sectionIndex: 0  // 0 = settings, 1 = routes
    property bool diagnosticsExpanded: false
    // 09G-W2.2: role identity is the stable core id, never a model row.
    property string roleId: ""
    property var roleData: ({})
    property var actions: (roleData && roleData.availableActions) ? roleData.availableActions : []
    signal roleActionRequested(string roleId, string action)

    // 09G-W2.6: operation-local result state. The global last-command strings
    // stay diagnostics-only; each form here shows its own pending/error and
    // keeps its controls disabled until the request completes.
    property string pendingRequestId: ""
    property string commandError: ""
    property string commandMessage: ""
    readonly property bool commandPending: root.pendingRequestId.length > 0
    // Draft snapshots taken when the request left: a successful completion
    // reloads the baseline only if the operator has not changed the draft
    // while the request was in flight (W2.5 draft separation).
    property var draftAtRequestStart: []
    property string routeAtRequestStart: ""

    function startRequest(id) {
        root.pendingRequestId = String(id || "")
        root.commandError = ""
        root.commandMessage = ""
        root.draftAtRequestStart = root.draftProfiles.slice()
        root.routeAtRequestStart = routeListEditor.text
    }

    // 09G-W2.7: one safety gate for every role action, primary and secondary
    // alike — a disconnect stays available while it reduces exposure
    // (safeToDisconnect), every other action is a mutation and closes with
    // the channel (safeToMutate). No special-casing of actions[0].
    function actionAllowed(action) {
        return action === "disconnect" ? Core.safeToDisconnect : Core.safeToMutate
    }

    Connections {
        target: Core
        function onCommandFinished(requestId, method, ok, message, fieldErrors) {
            if (requestId.length === 0 || requestId !== root.pendingRequestId) return
            root.pendingRequestId = ""
            if (ok) {
                root.commandMessage = message
                // The save landed and the authoritative snapshot of the same
                // frame already applied. The baseline reloads only when the
                // operator left the draft untouched mid-flight; an edit made
                // while the request travelled stays dirty for a re-save.
                if (method === "SetTunnelProfiles"
                        && JSON.stringify(root.draftProfiles)
                           === JSON.stringify(root.draftAtRequestStart))
                    root.resetProfileDraft()
                if (method === "SetRoutingList"
                        && routeListEditor.text === root.routeAtRequestStart)
                    root.resetRouteDraft()
                if (method === "RemoveTunnel" && roleRemoveDialog.opened)
                    roleRemoveDialog.accept()
            } else {
                root.commandError = message.length > 0
                        ? message : "Ядро отклонило действие."
            }
        }
    }

    // Membership draft for this role. Profiles are an explicit set, so the drawer edits a
    // list: one role may serve several profiles. "default" always contains every role and
    // is therefore not offered as a choice.
    property var draftProfiles: []

    function editableProfiles() {
        const revision = Core.revision
        const names = []
        for (let i = 0; i < Core.profiles.length; ++i) {
            const name = String(Core.profiles[i])
            if (name !== "default") names.push(name)
        }
        return names
    }

    function savedProfiles() {
        // 09G-W2.3: membership is keyed by the stable role id, not the label.
        const revision = Core.revision
        const names = Core.profilesForRole(String(root.roleId || "")) || []
        return names.filter(function(name) { return name !== "default" })
    }

    function profileSelected(name) {
        return root.draftProfiles.indexOf(name) !== -1
    }

    function setProfileSelected(name, selected) {
        const next = root.draftProfiles.filter(function(entry) { return entry !== name })
        if (selected) next.push(name)
        root.draftProfiles = next
    }

    function resetProfileDraft() {
        root.draftProfiles = root.savedProfiles()
    }

    readonly property bool profilesDirty: {
        const draft = root.draftProfiles.slice().sort().join(",")
        const saved = root.savedProfiles().slice().sort().join(",")
        return draft !== saved
    }

    Component.onCompleted: {
        resetProfileDraft()
        resetRouteDraft()
    }

    // 09G-W2.5: drafts load from the authoritative state when the drawer
    // opens or changes role (roleId changes), never on every live snapshot.
    onRoleIdChanged: {
        resetProfileDraft()
        resetRouteDraft()
    }

    // The route draft is explicit local state: while it is clean, a snapshot
    // refreshes its baseline; while it is dirty, the snapshot never
    // overwrites the operator's text.
    function resetRouteDraft() {
        routeListEditor.text = Core.routingLists[String(root.roleId || "")] || ""
    }

    function discardRoutes() {
        resetRouteDraft()
    }

    function val(key, fallback) {
        var v = root.roleData ? root.roleData[key] : undefined
        if (v === undefined || v === null || v === "") return fallback !== undefined ? fallback : "\u2014"
        return String(v)
    }
    // Per-family readiness rendering (roadmap §6.4): "не настроена", "готова"
    // or "недоступна · <reason>"; one family says nothing about the other.
    function familyReadiness(configured, ready, reason) {
        if (!configured) return "не настроена"
        return ready ? "готова" : "недоступна" + (reason && reason.length > 0 ? " · " + reason : "")
    }
    function familyReadinessColor(configured, ready) {
        if (!configured) return KikimoraTheme.textSecondary
        return ready ? KikimoraTheme.textPrimary : KikimoraTheme.warning
    }
    function yesNo(key) { return root.roleData && root.roleData[key] ? "yes" : "no" }
    function normalizedRoutes(raw) {
        const out = []
        const lines = String(raw || "").split("\n")
        for (let i = 0; i < lines.length; ++i) {
            const line = lines[i].trim()
            if (line.length > 0 && line.charAt(0) !== "#")
                out.push(line.toLowerCase())
        }
        return out.join("\n")
    }
    readonly property bool routeDirty: normalizedRoutes(routeListEditor.text) !==
                                       normalizedRoutes(Core.routingLists[String(root.roleId || "")] || "")

    // 09G-W2.8: one composite dirty answer for the close policy, the close
    // button and the discard dialog. W5 adds configDirty to this expression.
    readonly property bool dirty: root.routeDirty || root.profilesDirty

    // Human-readable list of the sections the operator changed.
    readonly property string dirtySectionsText: {
        const parts = []
        if (root.routeDirty) parts.push("маршруты")
        if (root.profilesDirty) parts.push("профили роли")
        return parts.join(" и ")
    }

    // 09G-W2.8: discarding restores every draft from the authoritative role
    // data, not only the routes.
    function discardAllDrafts() {
        resetProfileDraft()
        resetRouteDraft()
    }
    function routePlural(n, one, few, many) {
        const n10 = n % 10
        const n100 = n % 100
        if (n10 === 1 && n100 !== 11) return one
        if (n10 >= 2 && n10 <= 4 && (n100 < 12 || n100 > 14)) return few
        return many
    }
    function routeLineIsValid(value) {
        const v = value.toLowerCase()
        // Numeric dotted addresses must pass IP range validation; the domain
        // grammar alone would mistakenly accept 999.999.999.999.
        if (/^[0-9.]+(\/[0-9]+)?$/.test(v) &&
            !/^[0-9]{1,3}(\.[0-9]{1,3}){3}(\/[0-9]{1,2})?$/.test(v))
            return false
        if (/^(\*\.)?[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$/.test(v)
            && !/^[0-9.]+$/.test(v)) return true
        if (/^[0-9]{1,3}(\.[0-9]{1,3}){3}(\/[0-9]{1,2})?$/.test(v)) {
            const parts = v.split("/")
            if (parts.length > 1 && Number(parts[1]) > 32) return false
            return parts[0].split(".").every(p => Number(p) <= 255)
        }
        if (v.indexOf(":") >= 0 && /^[0-9a-f:]+(\/[0-9]{1,3})?$/.test(v)) {
            const parts = v.split("/")
            return parts.length === 1 || Number(parts[1]) <= 128
        }
        return false
    }
    function routeCount(wantEntries) {
        const lines = routeListEditor.text.split("\n")
        let n = 0
        for (let i = 0; i < lines.length; ++i) {
            const line = lines[i].trim()
            if (line.length === 0) continue
            const isComment = line.charAt(0) === "#"
            if (isComment !== wantEntries) n += 1
        }
        return n
    }
    function routeInvalid() {
        const lines = routeListEditor.text.split("\n")
        let n = 0
        for (let i = 0; i < lines.length; ++i) {
            const line = lines[i].trim()
            if (line.length === 0 || line.charAt(0) === "#") continue
            if (!root.routeLineIsValid(line)) n += 1
        }
        return n
    }

    function actionLabel(action) {
        switch (action) {
        case "connect": return "Connect this role"
        case "disconnect": return "Disconnect this role"
        case "retry": return "Retry this role"
        case "validate": return "Validate"
        case "rediscover": return "Rediscover endpoints"
        }
        return action
    }

    Layout.fillWidth: true
    spacing: 14

    RowLayout {
        Layout.fillWidth: true
        spacing: 10
        Text {
            objectName: "drawerRoleTitle"
            Layout.fillWidth: true
            text: root.roleData.label || "VPN role"
            color: KikimoraTheme.textPrimary
            font.pixelSize: 24
            font.weight: Font.Bold
            Accessible.role: Accessible.Heading
            Accessible.name: text
        }
        KStatusChip {
            objectName: "drawerRoleStateChip"
            state: root.val("state", "")
            text: root.val("stateText", "")
        }
    }

    Text {
        Layout.fillWidth: true
        text: root.val("protocol") + " \u00b7 " + root.val("server")
        color: KikimoraTheme.textSecondary
        font.pixelSize: 13
        wrapMode: Text.WordWrap
    }

    KButton {
        objectName: "roleActionButton"
        Layout.fillWidth: true
        Layout.topMargin: 10
        visible: root.actions.length > 0
        primary: true
        text: root.actions.length > 0 ? root.actionLabel(root.actions[0]) : ""
        accessibleText: text
        // Role actions follow their safety class (roadmap §10) through the
        // one shared gate, plus the operation-local pending state.
        enabled: root.actions.length > 0
                 && root.actionAllowed(root.actions[0])
                 && root.pendingRequestId === ""
        onClicked: {
            root.roleActionRequested(root.roleId, root.actions[0])
        }
    }

    Repeater {
        model: root.actions.slice(1)
        delegate: KButton {
            objectName: "roleSecondaryActionButton"
            required property string modelData
            Layout.fillWidth: true
            text: root.actionLabel(modelData)
            accessibleText: text
            // 09G-W2.7: secondary actions are gated like the primary —
            // previously this Repeater had no safety gate at all.
            enabled: root.actionAllowed(modelData) && root.pendingRequestId === ""
            onClicked: root.roleActionRequested(root.roleId, modelData)
        }
    }
    RowLayout {
        Layout.fillWidth: true
        spacing: 8
        KButton {
            objectName: "roleSettingsTab"
            Layout.fillWidth: true
            text: "Настройки"
            primary: root.sectionIndex === 0
            onClicked: root.sectionIndex = 0
        }
        KButton {
            objectName: "roleRoutesTab"
            Layout.fillWidth: true
            text: root.routeDirty ? "Маршруты •" : "Маршруты"
            primary: root.sectionIndex === 1
            onClicked: root.sectionIndex = 1
        }
    }

    ColumnLayout {
        id: roleSettingsSection
        Layout.fillWidth: true
        visible: root.sectionIndex === 0
        spacing: 10
        KSectionHeader { text: "Настройки роли" }
        KInfoRow { label: "Протокол"; value: root.val("protocol") }
        KInfoRow { label: "Сервер"; value: root.val("server") }
        KInfoRow { label: "Интерфейс"; value: root.val("interfaceName") }

        Text {
            Layout.fillWidth: true
            text: "Профили роли"
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
        }
        Column {
            id: roleProfileChoices
            Layout.fillWidth: true
            spacing: 2
            // 09G-W2.6: pending controls are disabled until completion.
            enabled: !root.commandPending
            Repeater {
                model: root.editableProfiles()
                delegate: KCheckRow {
                    objectName: "roleProfileOption"
                    width: roleProfileChoices.width
                    label: String(modelData)
                    checked: root.profileSelected(String(modelData))
                    onToggled: function(checked) { root.setProfileSelected(String(modelData), checked) }
                }
            }
        }
        Text {
            Layout.fillWidth: true
            visible: root.editableProfiles().length === 0
            text: "Других профилей нет: роль видна только в default."
            color: KikimoraTheme.textSecondary
            font.pixelSize: 11
            wrapMode: Text.WordWrap
        }
        KButton {
            objectName: "roleProfileSaveButton"
            Layout.fillWidth: true
            text: "Сохранить профили"
            enabled: root.profilesDirty && Core.safeToMutate && !root.commandPending
            onClicked: root.startRequest(Core.setTunnelProfiles(String(root.roleId || ""),
                                              root.draftProfiles.length > 0
                                                  ? root.draftProfiles : ["default"]))
        }

        Text {
            objectName: "roleCommandError"
            Layout.fillWidth: true
            visible: root.commandError.length > 0
            text: root.commandError
            color: KikimoraTheme.error
            font.pixelSize: 12
            wrapMode: Text.WordWrap
        }

        Text {
            Layout.fillWidth: true
            text: "Роль может входить в несколько профилей; default всегда содержит все роли. Адрес и параметры протокола пока не редактируются API ядра."
            wrapMode: Text.WordWrap
            color: KikimoraTheme.textSecondary
            font.pixelSize: 11
        }

        KButton {
            objectName: "roleRemoveButton"
            Layout.fillWidth: true
            text: "Удалить роль\u2026"
            enabled: Core.safeToMutate
            onClicked: roleRemoveDialog.open()
        }
        KDivider { Layout.fillWidth: true }

    }

    Dialog {
        id: roleRemoveDialog
        objectName: "roleRemoveDialog"
        parent: Overlay.overlay
        anchors.centerIn: parent
        width: Math.min(parent ? parent.width - 32 : 350, 380)
        modal: true
        title: "Удалить роль"
        standardButtons: Dialog.Cancel
        closePolicy: root.commandPending ? Popup.NoAutoClose : Popup.CloseOnEscape
        contentItem: ColumnLayout {
            spacing: 8
            Label {
                Layout.fillWidth: true
                wrapMode: Text.WordWrap
                color: KikimoraTheme.textPrimary
                text: "Конфиг туннеля «" + (root.roleData.label || "") + "» будет удалён с диска. Роль исчезнет из списка после рестарта ядра — перезапустите его, чтобы изменение применилось."
            }
            // 09G-W2.6: the dialog closes only after the command succeeds;
            // a rejection stays visible until the operator moves on.
            Text {
                objectName: "roleRemoveError"
                Layout.fillWidth: true
                visible: root.commandError.length > 0 && roleRemoveDialog.opened
                text: root.commandError
                color: KikimoraTheme.error
                font.pixelSize: 12
                wrapMode: Text.WordWrap
            }
        }
        footer: DialogButtonBox {
            KButton {
                text: "Отмена"
                enabled: !root.commandPending
                onClicked: roleRemoveDialog.reject()
            }
            KButton {
                objectName: "roleRemoveConfirmButton"
                text: "Удалить"
                enabled: !root.commandPending
                onClicked: {
                    // 09G-W2.3: the removal addresses the stable role id.
                    // 09G-W2.6: the completion, not the click, closes the
                    // dialog.
                    root.startRequest(Core.removeTunnel(String(root.roleId || "")))
                }
            }
        }
    }

    ColumnLayout {
        id: roleRoutesSection
        Layout.fillWidth: true
        visible: root.sectionIndex === 1
        spacing: 10
        KSectionHeader { text: "\u041c\u0430\u0440\u0448\u0440\u0443\u0442\u044b \u0440\u043e\u043b\u0438" }
        Text {
            Layout.fillWidth: true
            text: "\u0414\u043e\u043c\u0435\u043d\u044b \u0438 \u0430\u0434\u0440\u0435\u0441\u0430, \u043a\u043e\u0442\u043e\u0440\u044b\u0435 \u041b\u0435\u0448\u0438\u0439 \u0432\u0435\u0437\u0451\u0442 \u0447\u0435\u0440\u0435\u0437 \u044d\u0442\u043e\u0442 \u0442\u0443\u043d\u043d\u0435\u043b\u044c."
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
            wrapMode: Text.WordWrap
        }
        Rectangle {
            Layout.fillWidth: true
            Layout.preferredHeight: 150
            radius: KikimoraTheme.radiusSmall
            color: KikimoraTheme.surface
            border.width: 1
            border.color: KikimoraTheme.surfaceHover

            ScrollView {
                anchors.fill: parent
                anchors.margins: 6
                clip: true
                ScrollBar.vertical.policy: ScrollBar.AsNeeded

                TextArea {
                    id: routeListEditor
                    objectName: "routeListEditor"
                    // 09G-W2.6: pending controls are disabled until completion.
                    enabled: !root.commandPending
                    wrapMode: TextArea.Wrap
                    background: null
                    color: KikimoraTheme.textPrimary
                    placeholderTextColor: KikimoraTheme.textSecondary
                    selectionColor: KikimoraTheme.accent
                    // 09G-W2.5: the draft is explicit local state (loaded on
                    // roleId change and refreshed while clean), never a live
                    // binding that would destroy the operator's text.
                    text: ""
                }
            }
        }
        Text {
            objectName: "routeListStatus"
            Layout.fillWidth: true
            wrapMode: Text.WordWrap
            font.pixelSize: 12
            color: root.routeInvalid() > 0 ? KikimoraTheme.error : KikimoraTheme.textSecondary
            text: {
                if (routeListEditor.text.trim().length === 0)
                    return "\u0421\u043f\u0438\u0441\u043e\u043a \u043f\u0443\u0441\u0442 \u2014 \u041b\u0435\u0448\u0438\u0439 \u043d\u0435 \u0431\u0443\u0434\u0435\u0442 \u0432\u0435\u0437\u0442\u0438 \u0442\u0440\u0430\u0444\u0438\u043a \u044d\u0442\u043e\u0439 \u0440\u043e\u043b\u0438."
                const entries = root.routeCount(true)
                const comments = root.routeCount(false)
                const invalid = root.routeInvalid()
                let out = entries + " " + root.routePlural(entries, "\u0437\u0430\u043f\u0438\u0441\u044c", "\u0437\u0430\u043f\u0438\u0441\u0438", "\u0437\u0430\u043f\u0438\u0441\u0435\u0439")
                if (comments > 0)
                    out += " \u00b7 " + comments + " " + root.routePlural(comments, "\u043a\u043e\u043c\u043c\u0435\u043d\u0442\u0430\u0440\u0438\u0439", "\u043a\u043e\u043c\u043c\u0435\u043d\u0442\u0430\u0440\u0438\u044f", "\u043a\u043e\u043c\u043c\u0435\u043d\u0442\u0430\u0440\u0438\u0435\u0432")
                if (invalid > 0)
                    out += " \u00b7 " + invalid + " " + root.routePlural(invalid, "\u0441\u0442\u0440\u043e\u043a\u0430 \u043d\u0435 \u0440\u0430\u0441\u043f\u043e\u0437\u043d\u0430\u043d\u0430", "\u0441\u0442\u0440\u043e\u043a\u0438 \u043d\u0435 \u0440\u0430\u0441\u043f\u043e\u0437\u043d\u0430\u043d\u044b", "\u0441\u0442\u0440\u043e\u043a \u043d\u0435 \u0440\u0430\u0441\u043f\u043e\u0437\u043d\u0430\u043d\u044b")
                return out
            }
        }
        RowLayout {
            Layout.fillWidth: true
            spacing: 10

            KButton {
                objectName: "routeListSaveButton"
                Layout.fillWidth: true
                Layout.preferredHeight: 40
                text: "\u0421\u043e\u0445\u0440\u0430\u043d\u0438\u0442\u044c"
                primary: true
                enabled: root.routeDirty && root.routeInvalid() === 0 && Core.safeToMutate
                         && !root.commandPending
                onClicked: root.startRequest(Core.saveRoutingList(String(root.roleId || ""), routeListEditor.text))
            }

            Text {
                objectName: "routeListHint"
                Layout.fillWidth: true
                Layout.preferredWidth: 0
                // 09G-W2.6: the save result is operation-local; the global
                // last-command strings stay diagnostics-only.
                visible: root.commandMessage.length > 0 || root.commandError.length > 0
                text: root.commandError.length > 0 ? root.commandError : root.commandMessage
                color: root.commandError.length > 0 ? KikimoraTheme.error : KikimoraTheme.success
                font.pixelSize: 12
                wrapMode: Text.WordWrap
            }
        }

    }

    KDivider { Layout.fillWidth: true }

    KButton {
        objectName: "roleDiagnosticsToggle"
        visible: root.sectionIndex === 0
        Layout.fillWidth: true
        text: root.diagnosticsExpanded ? "Скрыть диагностику" : "Техническая информация"
        onClicked: root.diagnosticsExpanded = !root.diagnosticsExpanded
    }
    ColumnLayout {
        id: diagnosticsDetails
        visible: root.diagnosticsExpanded && root.sectionIndex === 0
        Layout.fillWidth: true
        spacing: 12
        KSectionHeader { text: "Connection" }
        KInfoRow { label: "Driver"; value: root.val("protocol") }
        KInfoRow { label: "Desired"; value: root.yesNo("desiredEnabled") }
        KInfoRow { label: "Operation"; value: root.val("operation") }
        KInfoRow {
            label: "Interface"
            value: root.val("interfaceName")
                   + (root.roleData.interfaceIndex !== undefined && root.roleData.interfaceIndex >= 0
                      ? " (ifindex " + root.roleData.interfaceIndex + ", mtu " + root.roleData.interfaceMtu + ")" : "")
        }
        KInfoRow {
            label: "Session"
            value: (root.roleData.sessionConnected ? "connected" : "not connected")
                   + (root.roleData.sessionEndpoint ? " \u00b7 " + root.roleData.sessionEndpoint : "")
        }
        KInfoRow {
            label: "Handshake age"
            value: (root.roleData.lastHandshakeAgeMs !== undefined && root.roleData.lastHandshakeAgeMs >= 0)
                   ? Math.round(root.roleData.lastHandshakeAgeMs / 1000) + " с назад" : "\u2014"
        }
        KInfoRow {
            label: "Traffic"
            value: "rx " + Math.round(root.roleData.sessionRxBytes || 0) + " B \u00b7 tx "
                   + Math.round(root.roleData.sessionTxBytes || 0) + " B"
        }

        KDivider { Layout.fillWidth: true }

        KSectionHeader { text: "Routing and Leshy" }
        KInfoRow { label: "Physical underlay"; value: Core.underlaySummary }
        KInfoRow { label: "Route target ready"; value: root.yesNo("routeReady") }
        KInfoRow { label: "Validated underlay epoch"; value: root.val("validatedUnderlayEpoch") }
        KInfoRow {
            label: "Текущая эпоха underlay"
            value: (Core.underlay && Core.underlay.epoch !== undefined)
                   ? String(Core.underlay.epoch) : "—"
        }
        KInfoRow {
            objectName: "drawerEpochLagRow"
            label: "Перевалидация"
            visible: {
                const validated = Number(root.roleData.validatedUnderlayEpoch || 0)
                const live = Number(Core.underlay && Core.underlay.epoch !== undefined ? Core.underlay.epoch : 0)
                return validated > 0 && live > 0 && validated < live
            }
            value: "нужна перевалидация"
            valueColor: KikimoraTheme.warning
        }
        KInfoRow { label: "Endpoint policy"; value: root.val("endpointState") }
        KInfoRow {
            label: "Resolved endpoints"
            value: (root.roleData.resolvedEndpoints && root.roleData.resolvedEndpoints.length > 0)
                   ? root.roleData.resolvedEndpoints.join(", ") : "\u2014"
        }
        KInfoRow {
            label: "Endpoint epoch"
            value: (root.roleData.appliedUnderlayEpoch !== undefined && root.roleData.appliedUnderlayEpoch > 0)
                   ? String(root.roleData.appliedUnderlayEpoch) : "\u2014"
        }
        KInfoRow {
            label: "Endpoint error"
            value: (root.roleData.endpointLastError && root.roleData.endpointLastError.length > 0)
                   ? root.roleData.endpointLastError : "\u2014"
        }
        KInfoRow {
            label: "Configured endpoints"
            value: (root.roleData.configuredEndpoints && root.roleData.configuredEndpoints.length > 0)
                   ? root.roleData.configuredEndpoints.join(", ") : "\u2014"
        }
        KInfoRow {
            label: "Live endpoints"
            value: (root.roleData.liveEndpoints && root.roleData.liveEndpoints.length > 0)
                   ? root.roleData.liveEndpoints.join(", ") : "\u2014"
        }
        // Family readiness is independent per family (roadmap §6.4): neither
        // is inferred from routeReady or from the other family.
        KInfoRow {
            objectName: "roleIpv4Readiness"
            label: "IPv4"
            value: root.familyReadiness(root.roleData.ipv4Configured,
                                        root.roleData.ipv4Ready,
                                        root.roleData.ipv4Reason)
            valueColor: root.familyReadinessColor(root.roleData.ipv4Configured,
                                                  root.roleData.ipv4Ready)
        }
        KInfoRow {
            objectName: "roleIpv6Readiness"
            label: "IPv6"
            value: root.familyReadiness(root.roleData.ipv6Configured,
                                        root.roleData.ipv6Ready,
                                        root.roleData.ipv6Reason)
            valueColor: root.familyReadinessColor(root.roleData.ipv6Configured,
                                                  root.roleData.ipv6Ready)
        }
        KInfoRow {
            objectName: "roleSelectedRoutes"
            label: "Маршруты (managed)"
            visible: !!root.roleData.selectedRoutes
                     && Object.keys(root.roleData.selectedRoutes).length > 0
            value: {
                const stats = root.roleData.selectedRoutes
                if (!stats) return ""
                const order = ["registered", "active", "parked", "retiring",
                               "drift_repairs", "park_pending", "park_applying",
                               "park_active", "park_retiring", "kernel_mutations",
                               "denials", "conflicts"]
                const parts = []
                for (let i = 0; i < order.length; ++i)
                    if (stats[order[i]] !== undefined)
                        parts.push(order[i] + " " + stats[order[i]])
                return parts.join(" · ")
            }
            valueColor: !!root.roleData.selectedRoutes
                        && ((root.roleData.selectedRoutes.denials || 0) > 0
                            || (root.roleData.selectedRoutes.conflicts || 0) > 0)
                            ? KikimoraTheme.warning : KikimoraTheme.textPrimary
        }
        // The list is the role itself: there is nothing to choose, the zone row only shows it.
        KInfoRow { label: "Список Лешего"; value: root.val("leshyZone") }

        // Per-role IPv6 policy for the generated Leshy zone: AAAA answers are
        // routed through this role's tunnel when the controller marks the
        // family ready; the controller stays the readiness authority.
        KSwitch {
            objectName: "roleIpv6Switch"
            Layout.fillWidth: true
            label: "IPv6 (AAAA) через туннель роли"
            // 09G-W2.6: the switch keeps showing the core-reported policy
            // while the request is in flight; a rejection surfaces below.
            enabled: Core.safeToMutate && !root.commandPending
            checked: root.roleData.leshyIpv6 !== undefined ? !!root.roleData.leshyIpv6 : true
            onToggled: function(checked) {
                if (typeof Core !== "undefined" && Core.setRoleIpv6) {
                    root.startRequest(Core.setRoleIpv6(root.roleId, checked))
                }
            }
        }

        KInfoRow {
            label: "Leshy publication"
            value: root.roleData.leshyPublished ? "Published" : "Withdrawn"
        }
        KInfoRow {
            label: "Parking"
            value: (root.roleData.parkingActive ? "active" : "inactive")
                   + " \u00b7 " + (root.roleData.parkedRoutes !== undefined ? root.roleData.parkedRoutes : 0) + " routes"
                   + ((root.roleData.parkedPrefixes && root.roleData.parkedPrefixes.length > 0)
                      ? " \u00b7 " + root.roleData.parkedPrefixes.join(", ") : "")
        }
        KInfoRow {
            label: "PID · Generation"
            value: (root.roleData.pid !== undefined && root.roleData.pid > 0 ? String(root.roleData.pid) : "\u2014")
                   + " \u00b7 "
                   + (root.roleData.generation !== undefined && root.roleData.generation > 0 ? String(root.roleData.generation) : "\u2014")
        }

        KDivider { Layout.fillWidth: true }

        KSectionHeader { text: "Recovery and validation" }
        KInfoRow { label: "Recovery step"; value: root.val("recoveryAction") }
        KInfoRow { label: "Recovery reason"; value: root.val("recoveryReason") }
        KInfoRow { label: "Recovery attempt"; value: root.val("recoveryAttempt") }
        KInfoRow {
            objectName: "drawerNextRetryRow"
            label: "Next retry"
            visible: root.roleData.nextRetryAt !== undefined && String(root.roleData.nextRetryAt).length > 0
            value: root.val("nextRetryAt")
        }
        KInfoRow {
            label: "Validation"
            value: (root.val("validationState", "").length > 0 ? root.val("validationState", "") : "\u2014")
                   + (root.val("validationReason", "").length > 0 ? " \u00b7 " + root.val("validationReason", "") : "")
        }
        KInfoRow { label: "Last recovery"; value: root.val("lastRecovery") }
        KInfoRow { label: "Last error"; value: root.val("lastError") }


        KDivider { Layout.fillWidth: true }

    }

    // 09G-W2.5: drafts reset only when the addressed role changes
    // (onRoleIdChanged above). A live snapshot refresh of the same role
    // updates the non-draft display fields immediately and refreshes a clean
    // draft's baseline, but never touches a dirty draft — the onSnapshotChanged
    // connection below is the only snapshot-side draft writer.
    Connections {
        target: Core
        function onSnapshotChanged() {
            // 09G-W2.3: the routing list is keyed by the stable role id.
            const stored = Core.routingLists[String(root.roleId || "")] || ""
            if (!root.routeDirty && routeListEditor.text !== stored)
                routeListEditor.text = stored
        }
    }
}
