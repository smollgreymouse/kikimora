import QtQuick
import QtQuick.Controls
import QtQuick.Layouts
import "../Theme"

// Labelled field. Read-only by default because most product values are core
// state, not inputs; editable mode is available for future settings.
ColumnLayout {
    id: root
    property string label: ""
    property string value: ""
    property bool readOnly: true
    property alias echoMode: field.echoMode
    // The edited text is part of the field's contract: a caller that binds a
    // value also needs to read back what the operator typed.
    property alias text: field.text
    // `edited` covers a completed edit; `textEdited` covers every keystroke, so
    // a caller can keep a draft in sync while the operator is still typing.
    signal textEdited(string value)
    signal edited(string value)

    spacing: 4
    Layout.fillWidth: true

    Text {
        text: root.label
        color: KikimoraTheme.textSecondary
        font.pixelSize: 11
    }
    TextField {
        id: field
        objectName: "kTextFieldInput"
        Layout.fillWidth: true
        // `value` is the initial/bound content; a caller that binds it keeps the
        // displayed text in sync, and an editable field additionally reports
        // every keystroke through `edited` and the `text` alias.
        text: root.value
        readOnly: root.readOnly
        selectByMouse: true
        Accessible.name: root.label
        onEditingFinished: root.edited(text)
        // A read-only field mirrors the bound value; an editable one owns its
        // text so a keystroke is never reverted by the binding it came from.
        onTextChanged: {
            if (root.readOnly) {
                root.value = text
                return
            }
            root.textEdited(text)
        }
        background: Rectangle {
            radius: KikimoraTheme.radiusSmall
            color: KikimoraTheme.surfaceBase
            border.width: field.activeFocus ? KikimoraTheme.focusRingWidth : 1
            border.color: field.activeFocus ? KikimoraTheme.accentPrimary : KikimoraTheme.borderSoft
        }
    }
}
