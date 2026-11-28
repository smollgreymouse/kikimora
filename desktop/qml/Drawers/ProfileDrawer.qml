import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import "../Controls"
import "../Theme"

// Roles of one profile plus the tunnel import, in the same bottom slide-out the role detail uses.
KDrawer {
    id: root
    objectName: "profileDrawer"

    property string profileName: ""
    property var roles: null
    property var profiles: []

    // 09G-W2.6: operation-local result of the tunnel import. The global
    // last-command strings stay diagnostics-only.
    property string importRequestId: ""
    property string importError: ""
    property string importMessage: ""

    // 09G-W2.5: role identity is the stable id, and selecting a role opens
    // the one canonical RoleDrawer (Main owns that wiring); the dead
    // roleMoveRequested path is gone.
    signal roleSelected(string roleId)

    Connections {
        target: Core
        function onCommandFinished(requestId, method, ok, message, fieldErrors) {
            if (requestId.length === 0 || requestId !== root.importRequestId) return
            root.importRequestId = ""
            if (ok) {
                root.importError = ""
                root.importMessage = message
                importField.text = ""
            } else {
                root.importError = message.length > 0
                        ? message : "Ядро отклонило добавление туннеля."
            }
        }
    }

    KSectionHeader { text: "Роли профиля " + root.profileName }

    // One shared role list: the sheet only narrows it to its own profile.
    KRoleList {
        Layout.fillWidth: true
        implicitHeight: 240
        rowName: "profileRoleRow"
        profile: root.profileName
        onRoleActivated: function(roleId) {
            root.roleSelected(roleId)
        }
    }


    Text {
        Layout.fillWidth: true
        visible: root.roles ? root.roles.rowCount() === 0 : false
        text: "В этом профиле пока нет ролей."
        color: KikimoraTheme.textSecondary
        font.pixelSize: 12
        wrapMode: Text.WordWrap
    }

    // The import lives in the drawer: the page keeps a single plus, for a new profile.
    KSectionHeader { text: "Добавить туннель" }

    Text {
        Layout.fillWidth: true
        text: "Вставьте ссылку vless://…, адрес шлюза OpenConnect (https://…) или JSON-конфиг туннеля."
        color: KikimoraTheme.textSecondary
        font.pixelSize: 12
        wrapMode: Text.WordWrap
    }

    TextArea {
        id: importField
        objectName: "importField"
        Layout.fillWidth: true
        Layout.preferredHeight: 100
        placeholderText: "vless://…   https://…   { … }"
        wrapMode: TextArea.Wrap
        color: KikimoraTheme.textPrimary
        placeholderTextColor: KikimoraTheme.textSecondary
        selectionColor: KikimoraTheme.accent
    }

    RowLayout {
        Layout.fillWidth: true
        spacing: 8

        KButton {
            objectName: "pasteImportButton"
            Layout.fillWidth: true
            Layout.preferredHeight: 40
            text: "Вставить из буфера"
            onClicked: importField.text = Desktop.clipboardText()
        }

        KButton {
            objectName: "addTunnelButton"
            Layout.fillWidth: true
            Layout.preferredHeight: 40
            text: "Добавить"
            primary: true
            // Pasting stays local (readable while mutations are blocked);
            // actually adding the tunnel is a core mutation.
            enabled: Core.safeToMutate && importField.text.trim().length > 0
                     && root.importRequestId.length === 0
            onClicked: {
                const requestId = Core.importTunnel(importField.text)
                if (requestId.length === 0) {
                    // Local classification refused the paste before any
                    // request was raised: say so operation-locally.
                    root.importMessage = ""
                    root.importError = "Не удалось распознать конфиг туннеля."
                } else {
                    root.importRequestId = requestId
                    root.importError = ""
                    root.importMessage = ""
                }
            }
        }
    }

    // The core's answer is the only honest source: on a real core a new tunnel file is
    // loaded on the next core restart, and the response says exactly that. A rejection
    // (bad name, missing credentials) lands here too - the operator clicked Add and
    // must see why nothing appeared.
    Text {
        objectName: "tunnelImportStatus"
        Layout.fillWidth: true
        visible: root.importMessage.length > 0 || root.importError.length > 0
        text: root.importError.length > 0 ? root.importError : root.importMessage
        color: root.importError.length > 0 ? KikimoraTheme.error : KikimoraTheme.textSecondary
        font.pixelSize: 12
        wrapMode: Text.WordWrap
    }

    Text {
        objectName: "importHint"
        Layout.fillWidth: true
        visible: text.length > 0
        text: importField.text.length > 0 ? Core.describeTunnelImport(importField.text) : ""
        color: KikimoraTheme.textSecondary
        font.pixelSize: 12
        wrapMode: Text.WordWrap
    }
}
