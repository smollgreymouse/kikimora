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
            // 09G-W4.8: the lifecycle dialogs close only on a MATCHING
            // successful completion; a rejection keeps them open with the
            // core's own reason.
            if (requestId.length > 0 && requestId === root.renameRequestId) {
                root.renameRequestId = ""
                if (ok) {
                    root.renameError = ""
                    const target = String(renameField.text).trim()
                    renameDialog.close()
                    root.profileRenamed(root.profileName, target)
                } else {
                    root.renameError = message.length > 0 ? message
                                                          : "Ядро отклонило переименование."
                }
                return
            }
            if (requestId.length > 0 && requestId === root.removeRequestId) {
                root.removeRequestId = ""
                if (ok) {
                    root.removeError = ""
                    removeDialog.close()
                    root.profileRemoved(root.profileName)
                } else {
                    root.removeError = message.length > 0 ? message
                                                          : "Ядро отклонило удаление профиля."
                }
                return
            }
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

    // 09G-W4.8: the profile lifecycle. Both controls require the core-reported
    // profile-crud-v1 capability; an older core keeps a read-only surface
    // instead of receiving a method it cannot parse.
    readonly property bool profileCrudSupported: Core.hasCapability("profile-crud-v1")
    readonly property bool profileDefaultsSupported: Core.hasCapability("profile-defaults-v1")
    readonly property bool renaming: renameRequestId.length > 0
    readonly property bool removing: removeRequestId.length > 0
    property string renameRequestId: ""
    property string renameError: ""
    property string removeRequestId: ""
    property string removeError: ""
    signal profileRenamed(string from, string to)
    signal profileRemoved(string name)

    RowLayout {
        Layout.fillWidth: true
        spacing: 8

        Text {
            Layout.fillWidth: true
            text: "Настройки профиля"
            color: KikimoraTheme.textPrimary
            font.pixelSize: 16
            font.weight: Font.DemiBold
        }

        KButton {
            objectName: "closeProfileDrawerButton"
            Layout.preferredHeight: 36
            text: "Закрыть"
            accessibleText: "Закрыть настройки профиля"
            onClicked: root.close()
        }
    }

    KComboBox {
        objectName: "profileDrawerProfileSelector"
        comboObjectName: "profileDrawerProfileCombo"
        Layout.fillWidth: true
        titleMode: true
        label: "Профиль для настроек"
        model: Core.profiles
        currentIndex: Math.max(0, Core.profiles.indexOf(root.profileName))
        enabled: Core.profiles.length > 1
        onActivated: function(index) {
            const selected = String(Core.profiles[index] || "")
            if (selected.length > 0) root.profileName = selected
        }
    }

    KSectionHeader { text: "Роли профиля " + root.profileName }

    Text {
        objectName: "inactiveProfileDefaultNote"
        Layout.fillWidth: true
        visible: root.profileDefaultsSupported
                 && root.profileName.length > 0
                 && root.profileName !== Core.activeProfile
        text: "Настройка сохранится для профиля «" + root.profileName
              + "» и применится при переключении на него."
        color: KikimoraTheme.textSecondary
        font.pixelSize: 12
        wrapMode: Text.WordWrap
    }

    KDefaultRouteRow {
        id: profileDefaultRouteRow
        Layout.fillWidth: true
        visible: root.profileDefaultsSupported
        roleLabels: profileRoleList.rolesForProfile().map(function(role) {
            return String(role.label || "")
        })
        roleIds: profileRoleList.rolesForProfile().map(function(role) {
            return String(role.roleId || "")
        })
        profile: root.profileName
        connectedRoleIds: profileRoleList.rolesForProfile().filter(function(role) {
            const state = String(role.state || "")
            return state !== "Stopped" && state !== "Failed"
        }).map(function(role) {
            return String(role.roleId || "")
        })
        mode: String(Core.profileDefaults[root.profileName] || "direct")
        mutationAllowed: Core.safeToMutate
        comboAccessibleName: "Маршрут по умолчанию для профиля " + root.profileName
        comboObjectName: "profileDefaultRouteCombo"
        reasonObjectName: "profileDefaultRouteReason"
        onModeSelected: function(mode) {
            profileDefaultRouteRow.pendingRequestId =
                    Core.setProfileDefault(root.profileName, mode)
        }
    }

    // --- profile lifecycle (rename / delete) ---
    ColumnLayout {
        Layout.fillWidth: true
        visible: root.profileCrudSupported && root.profileName !== "default"
        spacing: 6

        RowLayout {
            Layout.fillWidth: true
            spacing: 8

            KButton {
                objectName: "renameProfileButton"
                Layout.fillWidth: true
                Layout.preferredHeight: 36
                text: "Переименовать"
                enabled: Core.safeToMutate && !Core.compositionTransitionActive
                         && !root.renaming && !root.removing
                onClicked: renameDialog.open()
            }

            KButton {
                objectName: "deleteProfileButton"
                Layout.fillWidth: true
                Layout.preferredHeight: 36
                text: "Удалить"
                // Deleting the ACTIVE profile needs a fallback: the core
                // switches first, so the dialog refuses to proceed without one.
                enabled: Core.safeToMutate && !Core.compositionTransitionActive
                         && !root.renaming && !root.removing
                onClicked: {
                    removeFallback.currentIndex = removeFallback.firstUsableIndex()
                    removeDialog.open()
                }
            }
        }

        Text {
            objectName: "profileLifecycleError"
            Layout.fillWidth: true
            visible: root.renameError.length > 0 || root.removeError.length > 0
            text: root.renameError.length > 0 ? root.renameError : root.removeError
            color: KikimoraTheme.error
            font.pixelSize: 11
            wrapMode: Text.WordWrap
        }
    }

    KDialog {
        id: renameDialog
        objectName: "renameProfileDialog"
        title: "Переименовать профиль"
        modal: true
        // The dialog owns its own confirm/cancel pair: a standard OK button
        // would issue a second, unlabelled command.
        standardButtons: Dialog.NoButton

        ColumnLayout {
            Layout.fillWidth: true
            spacing: 8

            Text {
                Layout.fillWidth: true
                text: "Текущее имя: " + root.profileName
                color: KikimoraTheme.textSecondary
                font.pixelSize: 12
                wrapMode: Text.WordWrap
            }

            KTextField {
                id: renameField
                objectName: "renameProfileField"
                Layout.fillWidth: true
                label: "Новое имя профиля"
                readOnly: false
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 8

                KButton {
                    Layout.fillWidth: true
                    Layout.preferredHeight: 36
                    text: "Отмена"
                    onClicked: renameDialog.close()
                }

                KButton {
                    objectName: "confirmRenameProfileButton"
                    Layout.fillWidth: true
                    Layout.preferredHeight: 36
                    text: "Переименовать"
                    primary: true
                    enabled: Core.safeToMutate && renameField.text.trim().length > 0
                             && renameField.text.trim() !== root.profileName
                             && root.renameRequestId.length === 0
                    onClicked: {
                        root.renameError = ""
                        root.removeError = ""
                        root.renameRequestId = Core.renameProfile(root.profileName,
                                                                  renameField.text.trim())
                    }
                }
            }
        }
    }

    KDialog {
        id: removeDialog
        objectName: "deleteProfileDialog"
        title: "Удалить профиль"
        modal: true
        standardButtons: Dialog.NoButton

        ColumnLayout {
            Layout.fillWidth: true
            spacing: 8

            Text {
                Layout.fillWidth: true
                text: root.profileName === Core.activeProfile
                      ? "Профиль активен: ядро сначала переключится на выбранный резервный профиль."
                      : "Профиль будет удалён вместе с его настройками по умолчанию."
                color: KikimoraTheme.textSecondary
                font.pixelSize: 12
                wrapMode: Text.WordWrap
            }

            KComboBox {
                id: removeFallback
                objectName: "deleteProfileFallbackCombo"
                Layout.fillWidth: true
                visible: root.profileName === Core.activeProfile
                model: Core.profiles

                function firstUsableIndex() {
                    for (let i = 0; i < model.length; ++i) {
                        if (String(model[i]) !== root.profileName) return i
                    }
                    return -1
                }
                function fallbackName() {
                    if (root.profileName !== Core.activeProfile) return ""
                    return currentIndex >= 0 ? String(model[currentIndex]) : ""
                }
            }

            Text {
                Layout.fillWidth: true
                visible: root.profileName === Core.activeProfile
                         && removeFallback.firstUsableIndex() < 0
                text: "Нет другого профиля для переключения — удаление недоступно."
                color: KikimoraTheme.error
                font.pixelSize: 11
                wrapMode: Text.WordWrap
            }

            RowLayout {
                Layout.fillWidth: true
                spacing: 8

                KButton {
                    Layout.fillWidth: true
                    Layout.preferredHeight: 36
                    text: "Отмена"
                    onClicked: removeDialog.close()
                }

                KButton {
                    objectName: "confirmDeleteProfileButton"
                    Layout.fillWidth: true
                    Layout.preferredHeight: 36
                    text: "Удалить"
                    primary: true
                    enabled: Core.safeToMutate
                             && root.removeRequestId.length === 0
                             && (root.profileName !== Core.activeProfile
                                 || removeFallback.fallbackName().length > 0)
                    onClicked: {
                        root.renameError = ""
                        root.removeError = ""
                        root.removeRequestId = Core.removeProfile(root.profileName,
                                                                  removeFallback.fallbackName())
                    }
                }
            }
        }
    }

    // One shared role list: the sheet only narrows it to its own profile.
    KRoleList {
        id: profileRoleList
        Layout.fillWidth: true
        implicitHeight: 240
        rowName: "profileRoleRow"
        profile: root.profileName
        onRoleActivated: function(roleId) {
            root.roleSelected(roleId)
        }
    }


    // 09G-W4.8 (JRN-19): the empty hint counts the roles of THIS profile, the
    // same filtered model Home uses — never the global row count, which made
    // an empty profile look populated.
    readonly property int profileRoleCount: profileRoleList.count

    Text {
        Layout.fillWidth: true
        visible: root.profileRoleCount === 0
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
            Accessible.name: "Название роли"
            Layout.fillWidth: true
            placeholderText: "Название роли (обязательно)"
            color: KikimoraTheme.textPrimary
            placeholderTextColor: KikimoraTheme.textSecondary
        }

        TextArea {
            id: importField
            objectName: root.liveImportSupported ? "importField" : ""
            Accessible.name: "Данные для импорта туннеля"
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
