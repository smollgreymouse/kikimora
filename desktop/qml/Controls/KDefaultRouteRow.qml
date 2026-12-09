import QtQuick
import QtQuick.Layouts
import "../Theme"

// Last row of a profile's role list: where the traffic no role claims goes.
// 09G-W4.8: the row renders the CONFIGURED per-profile preference
// (Core.profileDefaults[profile]), not the global effective owner. The two are
// different concepts: a profile may store a future default for a role that is
// disconnected right now, and the switch to that profile stages it.
// A preference that points at a role from another profile is shown by name
// instead of being silently replaced with the first available option.
Item {
    id: root
    objectName: "defaultRouteRow"

    // Labels of the roles that belong to this profile, in list order.
    property var roleLabels: []
    // Stable role ids, parallel to roleLabels. The core stores an ID; the row
    // renders a label, so the two must never be confused (09G-W4.8).
    property var roleIds: []
    // Which profile this row edits: the current-profile context is never lost.
    property string profile: "default"
    // The connected roles of this profile, as stable ids. The ACTIVE profile
    // only accepts a connected role as its default; an inactive profile may
    // store a disconnected one as a future preference.
    property var connectedRoleIds: []
    // The confirmed preference: "direct" or the name of a role.
    property string mode: "direct"
    // A per-profile drawer can render this same control beside the main active
    // profile row, so its AT-SPI label must identify the selected profile.
    property string comboAccessibleName: "Маршрут по умолчанию"
    property string comboObjectName: "defaultRouteCombo"
    property string reasonObjectName: "defaultRouteReason"

    // True when the row edits the profile the core currently runs.
    readonly property bool activeProfile: profile === Core.activeProfile
    // A switch in flight rejects every other policy mutation.
    readonly property bool transitionActive: Core.compositionTransitionActive

    // The precondition the core enforces for the ACTIVE profile: a
    // disconnected role cannot become the live default route. The row shows
    // the reason instead of sending a command the core is guaranteed to reject.
    function choiceDisabled(choice) {
        if (!activeProfile) return false
        if (choice === "direct") return false
        return connectedRoleIds.indexOf(choice) < 0
    }

    readonly property string disabledReason: "Сначала подключите роль"
    // Default-route changes are core mutations: the row closes with the rest
    // of the mutating surface when Core.safeToMutate is false.
    property bool mutationAllowed: true
    // 09G-W2.6: operation-local result state. Main starts the request and
    // stores the returned id here; the row disables its combo until the
    // completion arrives and shows a rejection under the rule text.
    property string pendingRequestId: ""
    property string commandError: ""

    readonly property string directLabel: "Напрямую"
    readonly property var options: [directLabel].concat(roleLabels)

    // The display label of a stored role id; an unknown id stays visible as
    // itself instead of silently collapsing into the first option.
    function labelForId(id) {
        if (id === "direct" || id === "") return directLabel
        const index = roleIds.indexOf(id)
        if (index >= 0 && index < roleLabels.length) return String(roleLabels[index])
        return id
    }

    // The stable id behind one option label.
    function idForOption(optionLabel) {
        if (optionLabel === directLabel) return "direct"
        const index = roleLabels.indexOf(optionLabel)
        if (index >= 0 && index < roleIds.length) return String(roleIds[index])
        return String(optionLabel)
    }

    signal modeSelected(string mode)

    // The label the combo shows for the confirmed preference.
    readonly property string modeLabel: labelForId(mode)

    function indexForMode() {
        // "direct" is shown as the first option under its human label, not by value.
        if (mode === "direct" || mode === "") return 0
        const index = options.indexOf(labelForId(mode))
        return index
    }

    // The inline precondition line. It appears when the stored preference
    // cannot be made effective in the active profile (the role is disconnected)
    // OR when the operator just tried exactly such a choice — either way the
    // row explains the requirement instead of offering an impossible action.
    property string blockedChoice: ""
    readonly property string currentReason: {
        if (blockedChoice.length > 0) return disabledReason
        if (choiceDisabled(mode)) return disabledReason
        return ""
    }

    implicitHeight: 64
                    + (reasonText.visible ? reasonText.height + 6 : 0)
                    + (errorText.visible ? errorText.height + 8 : 0)

    Connections {
        target: Core
        function onCommandFinished(requestId, method, ok, message, fieldErrors) {
            if (requestId.length === 0 || requestId !== root.pendingRequestId) return
            root.pendingRequestId = ""
            root.commandError = ok ? "" : (message.length > 0
                    ? message : "Ядро отклонило изменение маршрута.")
        }
    }

    Rectangle {
        anchors.fill: parent
        radius: KikimoraTheme.radiusSmall
        color: KikimoraTheme.surfaceRaised
        border.width: 1
        border.color: KikimoraTheme.borderSoft

        RowLayout {
            anchors.fill: parent
            anchors.leftMargin: 14
            anchors.rightMargin: 12
            spacing: 10

            ColumnLayout {
                Layout.fillWidth: true
                spacing: 2

                Text {
                    Layout.fillWidth: true
                    text: "Маршрут по умолчанию"
                    color: KikimoraTheme.textPrimary
                    font.pixelSize: 13
                    font.weight: Font.DemiBold
                    elide: Text.ElideRight
                }

                Text {
                    Layout.fillWidth: true
                    text: "Трафик вне ролей"
                    color: KikimoraTheme.textSecondary
                    font.pixelSize: 11
                    elide: Text.ElideRight
                }
            }

            KComboBox {
                id: combo
                objectName: root.comboObjectName
                accessibleName: root.comboAccessibleName
                Layout.preferredWidth: 132
                model: root.options
                enabled: root.mutationAllowed
                         && !root.transitionActive
                         && root.pendingRequestId.length === 0
                placeholderText: root.mode !== "direct" && root.indexForMode() < 0
                                 ? root.modeLabel + " · другой профиль" : ""
                onActivated: function(index) {
                    const chosen = String(root.options[index])
                    const value = root.idForOption(chosen)
                    // 09G-W4.8: an impossible choice is never sent. The row
                    // shows why instead, so the operator gets a precondition
                    // and not an invisible guaranteed rejection.
                    if (root.choiceDisabled(value)) {
                        // The row states the precondition; it never sends a
                        // command the core is guaranteed to reject.
                        root.blockedChoice = value
                        root.commandError = ""
                        combo.currentIndex = root.indexForMode()
                        return
                    }
                    root.blockedChoice = ""
                    root.commandError = ""
                    root.modeSelected(value)
                    // The core confirms through `mode`; until it does, the row keeps
                    // showing the last confirmed preference instead of an unconfirmed choice.
                    combo.currentIndex = root.indexForMode()
                }
            }
        }
    }

    // The precondition line: the confirmed preference cannot be made effective
    // in the ACTIVE profile while that role is disconnected (09G-W4.8,
    // JRN-18). The row states the requirement instead of offering a choice the
    // core is guaranteed to reject.
    Text {
        id: reasonText
        objectName: root.reasonObjectName
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.top: parent.top
        anchors.topMargin: 62
        visible: text.length > 0 && !errorText.visible
        text: root.currentReason
        color: KikimoraTheme.textSecondary
        font.pixelSize: 11
        wrapMode: Text.WordWrap
    }

    Text {
        id: errorText
        objectName: "defaultRouteError"
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.top: parent.top
        anchors.topMargin: reasonText.visible ? 62 + reasonText.height + 6 : 62
        visible: root.commandError.length > 0
        text: root.commandError
        color: KikimoraTheme.error
        font.pixelSize: 11
        wrapMode: Text.WordWrap
    }

    // The combo only ever shows the confirmed rule: a click snaps back until the
    // core replies, a model rebuild re-resolves the index, and a rule that points
    // at another profile's role stays a name instead of becoming the first option.
    function enforceIndex() {
        combo.currentIndex = root.indexForMode()
    }

    Component.onCompleted: enforceIndex()
    onModeChanged: enforceIndex()
    onRoleIdsChanged: relabelTimer.restart()
    // The model can be populated after the component completes (role labels arrive
    // with a later snapshot), so the index is re-resolved whenever the count moves.
    Connections {
        target: combo
        function onCountChanged() { root.enforceIndex() }
    }
    // A deferred re-resolve owned by the row itself: Qt.callLater keeps evaluating
    // after the row is destroyed by a list rebuild (invalid-context TypeError on
    // Qt 6.10), while a child Timer dies with the row.
    Timer {
        id: relabelTimer
        interval: 0
        onTriggered: root.enforceIndex()
    }
    onRoleLabelsChanged: relabelTimer.restart()
}
