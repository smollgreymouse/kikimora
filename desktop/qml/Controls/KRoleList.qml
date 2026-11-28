import QtQuick
import QtQuick.Layouts
import "../Theme"

// One role list for the whole UI: the main page, the profile sheet and the routing page all show
// the same rows and differ only by which profile filters them. A click always means "open the
// role", the caller decides what the panel does with it.
Item {
    id: root

    // Profile whose roles are listed. Empty means every role.
    property string profile: ""
    // Optional height limit; the list scrolls inside it.
    property int maximumHeight: 0
    // Name of the row objects: pages that render more than one such list keep them apart.
    property string rowName: "roleRow"

    // 09G-W2.5: activation carries the stable role id, and the per-row inline
    // detail panel is gone — one canonical RoleDrawer serves every path
    // (JRN-23: a single action path instead of two drifting copies).
    signal roleActivated(string roleId)

    function activate(roleId) {
        root.roleActivated(roleId)
    }

    implicitHeight: list.contentHeight
    readonly property int count: list.count

    function rolesForProfile() {
        const revision = Core.revision
        const out = []
        for (let i = 0; i < Core.roles.rowCount(); ++i) {
            const role = Core.roles.get(i)
            if (!role || role.label === undefined) continue
            if (root.profile.length > 0) {
                // 09G-W2.5: membership is keyed by the stable role id. A role
                // without a recorded membership is shown everywhere: a fresh
                // role must not disappear from the page that created it.
                const membership = Core.profilesForRole(String(role.roleId || "")) || []
                if (membership.length > 0 && membership.indexOf(root.profile) < 0)
                    continue
            }
            out.push(role)
        }
        return out
    }

    ListView {
        id: list
        anchors.fill: parent

        spacing: 8
        clip: true
        model: root.rolesForProfile()

        delegate: Item {
            id: rowItem
            required property int index
            required property var modelData

            width: ListView.view.width
            height: row.implicitHeight

            KRoleSummaryRow {
                id: row
                width: parent.width
                height: implicitHeight
                rowName: root.rowName
                label: String(modelData.label || "")
                protocol: String(modelData.protocol || "")
                server: String(modelData.server || "")
                state: String(modelData.state || "")
                stateText: String(modelData.stateText || "")
                onOpenRequested: root.activate(String(rowItem.modelData.roleId || ""))
            }
        }
    }
}
