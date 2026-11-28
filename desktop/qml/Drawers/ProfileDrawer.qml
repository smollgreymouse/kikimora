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

    // 09G-W3.9: the core-reported semantic capabilities gate the import and
    // create modes. A core without live-role-crud-v1 keeps the legacy JSON
    // spec create (the compatibility wire method); a core with them gets the
    // canonical import and the structured OpenConnect wizard — the desktop
    // is never a protocol authority either way.
    readonly property bool liveImportSupported:
        Core.hasCapability("canonical-import-v1") && Core.hasCapability("live-role-crud-v1")
    readonly property bool openConnectCreateSupported:
        Core.hasCapability("openconnect-create-v1") && Core.hasCapability("live-role-crud-v1")
    readonly property bool legacyCreateOnly: !liveImportSupported && !openConnectCreateSupported

    // 09G-W2.6: operation-local result of the tunnel create. The global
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
                roleNameField.text = ""
                ocNameField.text = ""
                ocGatewayField.text = ""
                ocUserField.text = ""
                ocGroupField.text = ""
                ocSecretField.text = ""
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

    // --- 09G-W3.9 import mode: raw share text + explicit name + profile ---
    ColumnLayout {
        Layout.fillWidth: true
        visible: root.liveImportSupported
        spacing: 8

        Text {
            Layout.fillWidth: true
            text: "Вставьте ссылку общего доступа (vless://…, vpn://…, wg://…) и назовите роль."
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
            wrapMode: Text.WordWrap
        }

        TextField {
            id: roleNameField
            objectName: root.liveImportSupported ? "roleNameField" : ""
            Layout.fillWidth: true
            placeholderText: "Название роли (обязательно)"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }

        TextArea {
            id: importField
            objectName: root.liveImportSupported ? "importField" : ""
            Layout.fillWidth: true
            Layout.preferredHeight: 100
            placeholderText: "vless://…   vpn://…   wg://…"
            wrapMode: TextArea.Wrap
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
            selectionColor: KikimoraTheme.accent
        }

        Text {
            Layout.fillWidth: true
            text: "Профиль: " + (root.profileName.length > 0 ? root.profileName : "default")
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
        }

        RowLayout {
            Layout.fillWidth: true
            spacing: 8

            KButton {
                objectName: root.liveImportSupported ? "pasteImportButton" : ""
                Layout.fillWidth: true
                Layout.preferredHeight: 40
                text: "Вставить из буфера"
                onClicked: importField.text = Desktop.clipboardText()
            }

            KButton {
                objectName: root.liveImportSupported ? "addTunnelButton" : ""
                Layout.fillWidth: true
                Layout.preferredHeight: 40
                text: "Добавить"
                primary: true
                enabled: Core.safeToMutate && importField.text.trim().length > 0
                         && roleNameField.text.trim().length > 0
                         && root.importRequestId.length === 0
                onClicked: {
                    root.importRequestId = Core.importTunnel(
                        importField.text, roleNameField.text.trim(),
                        root.profileName.length > 0 ? root.profileName : "default")
                    root.importError = ""
                    root.importMessage = ""
                }
            }
        }
    }

    // --- 09G-W3.9 OpenConnect mode: the structured create wizard ---
    ColumnLayout {
        Layout.fillWidth: true
        visible: root.openConnectCreateSupported
        spacing: 8

        Text {
            Layout.fillWidth: true
            text: "OpenConnect — структурированная форма: шлюз, пользователь и пароль или токен."
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
            wrapMode: Text.WordWrap
        }

        TextField {
            id: ocNameField
            objectName: "ocNameField"
            Layout.fillWidth: true
            placeholderText: "Название роли (обязательно)"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }
        TextField {
            id: ocGatewayField
            objectName: "ocGatewayField"
            Layout.fillWidth: true
            placeholderText: "Шлюз (https://vpn.example)"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }
        TextField {
            id: ocUserField
            objectName: "ocUserField"
            Layout.fillWidth: true
            placeholderText: "Пользователь"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }
        TextField {
            id: ocGroupField
            objectName: "ocGroupField"
            Layout.fillWidth: true
            placeholderText: "Auth group (необязательно)"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }
        RowLayout {
            Layout.fillWidth: true
            spacing: 8
            KComboBox {
                id: ocMethod
                objectName: "ocMethodCombo"
                Layout.fillWidth: true
                model: ["password", "token"]
                currentIndex: 0
            }
        }
        TextField {
            id: ocSecretField
            objectName: "ocSecretField"
            Layout.fillWidth: true
            echoMode: TextInput.Password
            placeholderText: ocMethod.currentText === "token" ? "Токен" : "Пароль"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }
        Text {
            Layout.fillWidth: true
            text: "Профиль: " + (root.profileName.length > 0 ? root.profileName : "default")
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
        }

        KButton {
            objectName: root.openConnectCreateSupported ? "addOpenConnectButton" : ""
            Layout.fillWidth: true
            Layout.preferredHeight: 40
            text: "Добавить OpenConnect"
            primary: true
            enabled: Core.safeToMutate && ocNameField.text.trim().length > 0
                     && ocGatewayField.text.trim().length > 0
                     && ocUserField.text.trim().length > 0
                     && ocSecretField.text.length > 0
                     && root.importRequestId.length === 0
            onClicked: {
                root.importRequestId = Core.createOpenConnectTunnel({
                    "name": ocNameField.text.trim(),
                    "profile": root.profileName.length > 0 ? root.profileName : "default",
                    "gateway": ocGatewayField.text.trim(),
                    "username": ocUserField.text.trim(),
                    "auth_group": ocGroupField.text.trim(),
                    "auth_method": ocMethod.currentText,
                    "secret": ocSecretField.text
                })
                root.importError = ""
                root.importMessage = ""
            }
        }
    }

    // --- legacy fallback: a core without the live semantics keeps the
    // compatibility spec create ---
    ColumnLayout {
        Layout.fillWidth: true
        visible: root.legacyCreateOnly
        spacing: 8

        Text {
            Layout.fillWidth: true
            text: "Ядро без живого импорта: вставьте JSON-конфиг туннеля (он загрузится при рестарте ядра)."
            color: KikimoraTheme.textSecondary
            font.pixelSize: 12
            wrapMode: Text.WordWrap
        }

        TextArea {
            id: legacyImportField
            objectName: root.legacyCreateOnly ? "importField" : ""
            Layout.fillWidth: true
            Layout.preferredHeight: 100
            placeholderText: "{ … }"
            wrapMode: TextArea.Wrap
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
            selectionColor: KikimoraTheme.accent
        }

        RowLayout {
            Layout.fillWidth: true
            spacing: 8

            KButton {
                objectName: root.legacyCreateOnly ? "pasteImportButton" : ""
                Layout.fillWidth: true
                Layout.preferredHeight: 40
                text: "Вставить из буфера"
                onClicked: legacyImportField.text = Desktop.clipboardText()
            }

            KButton {
                objectName: root.legacyCreateOnly ? "addTunnelButton" : ""
                Layout.fillWidth: true
                Layout.preferredHeight: 40
                text: "Добавить"
                primary: true
                enabled: Core.safeToMutate && legacyImportField.text.trim().length > 0
                         && root.importRequestId.length === 0
                onClicked: {
                    var spec = {}
                    try { spec = JSON.parse(legacyImportField.text) } catch (e) { spec = {} }
                    root.importRequestId = Core.createTunnel(spec)
                    root.importError = ""
                    root.importMessage = ""
                }
            }
        }
    }

    // The core's answer is the only honest source: the operation-local
    // status shows exactly what the core answered, including a per-field
    // rejection (09G-W3.8 field_errors).
    Text {
        objectName: "tunnelImportStatus"
        Layout.fillWidth: true
        visible: root.importMessage.length > 0 || root.importError.length > 0
        text: root.importError.length > 0 ? root.importError : root.importMessage
        color: root.importError.length > 0 ? KikimoraTheme.error : KikimoraTheme.textSecondary
        font.pixelSize: 12
        wrapMode: Text.WordWrap
    }
}
