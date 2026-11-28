#pragma once

#include <QAbstractListModel>
#include <QStringList>
#include <QVariantMap>
#include <QVector>

struct RoleSnapshot
{
    QString id;
    QString label;
    QString protocol;
    QString server;
    QString state;
    bool desiredEnabled = false;
    qulonglong operation = 0;
    qulonglong validatedUnderlayEpoch = 0;
    QString stateText;
    QString interfaceName;
    QString underlay;
    QString endpointState;
    bool leshyPublished = false;
    int parkedRoutes = 0;
    QString lastRecovery;
    QString lastError;
    QString recoveryAction;
    QString recoveryReason;
    int recoveryAttempt = 0;
    QString nextRetryAt;
    QString validationState;
    QString validationReason;
    QStringList configuredEndpoints;
    QStringList liveEndpoints;
    QString leshyZone;
    bool leshyIpv6 = true;
    bool parkingActive = false;
    bool routeReady = false;
    int interfaceIndex = -1;
    int interfaceMtu = -1;
    bool sessionConnected = false;
    double sessionRxBytes = 0;
    double sessionTxBytes = 0;
    QString sessionEndpoint;
    qint64 lastHandshakeAgeMs = -1;
    QStringList resolvedEndpoints;
    QString endpointLastError;
    qulonglong appliedUnderlayEpoch = 0;
    QStringList parkedPrefixes;
    int pid = -1;
    qulonglong generation = 0;
    QStringList availableActions;
    // Independent per-family readiness from roles[].families (U1): a family is
    // ready only when the core says so; one family never implies the other and
    // neither is derived from routeReady.
    bool ipv4Configured = false;
    bool ipv4Ready = false;
    QString ipv4Reason;
    bool ipv6Configured = false;
    bool ipv6Ready = false;
    QString ipv6Reason;
    // roles[].selected_routes counters (managed selected routing), as the core
    // publishes them. Empty when the core reports none.
    QVariantMap selectedRoutes;
    // 09G-W5.3: the CONFIGURED projection (roles[].configured). These are what
    // the operator can edit and what a stopped role still shows; they never
    // replace the runtime fields above.
    QString displayName;
    QString configuredInterface;
    QStringList configuredAddresses;
    int configuredMtu = -1;
    // Protocol-specific configured fields as one map: the contract stays
    // extensible per protocol without a parallel C++ struct per protocol.
    QVariantMap configuredProtocol;
};

class RoleListModel final : public QAbstractListModel
{
    Q_OBJECT

public:
    enum Roles {
        IdRole = Qt::UserRole + 1,
        LabelRole,
        ProtocolRole,
        ServerRole,
        StateRole,
        StateTextRole,
        InterfaceRole,
        UnderlayRole,
        EndpointStateRole,
        LeshyPublishedRole,
        ParkedRoutesRole,
        LastRecoveryRole,
        LastErrorRole,
        DesiredEnabledRole,
        OperationRole,
        ValidatedUnderlayEpochRole,
        RecoveryActionRole,
        RecoveryReasonRole,
        RecoveryAttemptRole,
        NextRetryAtRole,
        ValidationStateRole,
        ValidationReasonRole,
        ConfiguredEndpointsRole,
        LiveEndpointsRole,
        LeshyZoneRole,
        LeshyIpv6Role,
        ParkingActiveRole,
        AvailableActionsRole,
        RouteReadyRole,
        InterfaceIndexRole,
        InterfaceMtuRole,
        SessionConnectedRole,
        SessionRxBytesRole,
        SessionTxBytesRole,
        SessionEndpointRole,
        LastHandshakeAgeMsRole,
        ResolvedEndpointsRole,
        EndpointLastErrorRole,
        AppliedUnderlayEpochRole,
        ParkedPrefixesRole,
        PidRole,
        GenerationRole,
        Ipv4ConfiguredRole,
        Ipv4ReadyRole,
        Ipv4ReasonRole,
        Ipv6ConfiguredRole,
        Ipv6ReadyRole,
        Ipv6ReasonRole,
        SelectedRoutesRole,
        // 09G-W5.3: the configured projection.
        DisplayNameRole,
        ConfiguredInterfaceRole,
        ConfiguredAddressesRole,
        ConfiguredMtuRole,
        ConfiguredProtocolRole
    };
    Q_ENUM(Roles)

    explicit RoleListModel(QObject *parent = nullptr);

    int rowCount(const QModelIndex &parent = QModelIndex()) const override;
    QVariant data(const QModelIndex &index, int role = Qt::DisplayRole) const override;
    QHash<int, QByteArray> roleNames() const override;

    void setRoles(QVector<RoleSnapshot> roles);
    void updateRole(int row, const RoleSnapshot &role);
    RoleSnapshot roleAt(int row) const;

    Q_INVOKABLE QVariantMap get(int row) const;
    // 09G-W2.1: stable-id surface. Identity is RoleSnapshot::id (the core's
    // technical role id), never the display label and never a model row;
    // QML must not hold a persistent QModelIndex across snapshots.
    Q_INVOKABLE QVariantMap getById(const QString &id) const;
    Q_INVOKABLE int rowForId(const QString &id) const;

    void clear();
    void addRole(const RoleSnapshot &role);

private:
    QVariantMap toVariantMap(const RoleSnapshot &item) const;
    QVector<RoleSnapshot> m_roles;
};
