import QtQuick
import QtQuick.Layouts
import "../Theme"

// Last row of a profile's role list: where the traffic no role claims goes.
// The core keeps one global rule, but the choice is always made from the roles
// that are actually present in the profile the user is looking at. A rule that
// points at a role from another profile is shown by name instead of being
// silently replaced with the first available option.
Item {
    id: root
    objectName: "defaultRouteRow"

    // Labels of the roles that belong to this profile, in list order.
    property var roleLabels: []
    // The confirmed rule: "direct" or the name of a role.
    property string mode: "direct"
    property string comboObjectName: "defaultRouteCombo"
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

    signal modeSelected(string mode)

    function indexForMode() {
        // "direct" is shown as the first option under its human label, not by value.
        if (mode === "direct") return 0
        return options.indexOf(mode)
    }

    implicitHeight: 64 + (errorText.visible ? errorText.height + 8 : 0)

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
                accessibleName: "Маршрут по умолчанию"
                Layout.preferredWidth: 132
                model: root.options
                enabled: root.mutationAllowed && root.pendingRequestId.length === 0
                placeholderText: root.mode !== "direct" ? root.mode + " · другой профиль" : ""
                onActivated: function(index) {
                    const chosen = String(root.options[index])
                    root.modeSelected(chosen === root.directLabel ? "direct" : chosen)
                    // The core confirms through `mode`; until it does, the row keeps
                    // showing the last confirmed rule instead of an unconfirmed choice.
                    combo.currentIndex = root.indexForMode()
                }
            }
        }
    }

    Text {
        id: errorText
        objectName: "defaultRouteError"
        anchors.left: parent.left
        anchors.right: parent.right
        anchors.top: parent.top
        anchors.topMargin: 62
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
