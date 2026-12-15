#include "core/RealCoreClient.h"
#include "support/LiveCoreFixture.h"

#include <QElapsedTimer>
#include <QSignalSpy>
#include <QTest>

// Layer C (U5): real kikimora-core process + real IPC + real temp filesystem
// through the hermetic LiveCoreFixture — no QML, protocol/round-trip proof
// only. The suite owns its core, so a missing binary is a harness failure,
// never a skip (docs/roadmap.md §12).

namespace {
int commandCompletionIndex(const QSignalSpy &spy, int from, const QString &method,
                           const QString &requestId = {})
{
    for (int i = from; i < spy.size(); ++i) {
        const QList<QVariant> arguments = spy.at(i);
        if (arguments.size() >= 4 && arguments.at(1).toString() == method &&
            (requestId.isEmpty() || arguments.at(0).toString() == requestId))
            return i;
    }
    return -1;
}

// Ready readiness reads the display state: a schema-2 core reports the raw
// transport state ("online"), the display mapping stays "Ready" either way.
bool allRoles(RealCoreClient &client, const QString &displayState)
{
    if (client.roles()->rowCount() != 2) return false;
    for (int row = 0; row < client.roles()->rowCount(); ++row) {
        const RoleSnapshot role = client.roles()->roleAt(row);
        if (role.stateText != displayState) return false;
        if (displayState == QStringLiteral("Ready") && !role.sessionConnected) return false;
    }
    return true;
}
} // namespace

class RealCoreEndToEndTest final : public QObject
{
    Q_OBJECT

private slots:
    void handshakeSnapshotAndLifecycle()
    {
        QString coreBinary, toadBinary, error;
        QVERIFY2(UiTest::LiveCoreFixture::resolveBinaries(&coreBinary, &toadBinary, &error),
                 qPrintable(error));
        UiTest::LiveCoreFixture fixture(coreBinary, toadBinary);
        QVERIFY2(fixture.start(&error), qPrintable(error));

        RealCoreClient client(fixture.socketPath(), nullptr);
        // Handshake v3 + authoritative Snapshot + Subscribe happened once the
        // revision advances and the deterministic roles are mapped.
        QTRY_VERIFY_WITH_TIMEOUT(client.revision() > 0, 5000);
        QCOMPARE(client.apiCompatible(), true);
        QVERIFY(client.coreCapabilities().contains(QStringLiteral("Subscribe")));
        QCOMPARE(client.commandChannelReady(), true);
        QTRY_VERIFY_WITH_TIMEOUT(client.roles()->rowCount() == 2, 3000);
        QCOMPARE(client.profiles().contains(QStringLiteral("default")), true);
        QCOMPARE(client.profiles().contains(QStringLiteral("work")), true);
        QCOMPARE(client.profiles().contains(QStringLiteral("home")), true);

        const qulonglong initialRevision = client.revision();

        // Role actions drive the real core through the fake Toad transports.
        QSignalSpy commandFinished(&client, &CoreBackend::commandFinished);
        QVERIFY(commandFinished.isValid());
        const int beforeAlphaConnect = commandFinished.size();
        const QString alphaRequest = client.roleActionByName(QStringLiteral("alpha"),
                                                              QStringLiteral("connect"));
        QVERIFY(!alphaRequest.isEmpty());
        QElapsedTimer commandTimer;
        commandTimer.start();
        int alphaCompletion = -1;
        while ((alphaCompletion = commandCompletionIndex(commandFinished, beforeAlphaConnect,
                                                          QStringLiteral("ConnectRole"), alphaRequest)) < 0 &&
               commandTimer.elapsed() < 5000)
            QTest::qWait(25);
        QVERIFY2(alphaCompletion >= 0,
                 qPrintable(QStringLiteral("ConnectRole produced no completion: %1; safe=%2 managed=%3 authority=%4")
                                .arg(client.lastCommandError())
                                .arg(client.safeToMutate())
                                .arg(client.managedMode())
                                .arg(client.routeAuthorityReady())));
        const QList<QVariant> alphaResult = commandFinished.at(alphaCompletion);
        QVERIFY2(alphaResult.at(2).toBool(), qPrintable(alphaResult.at(3).toString()));
        {
            QElapsedTimer readyTimer;
            readyTimer.start();
            while (client.roles()->roleAt(0).stateText != QStringLiteral("Ready")
                   && readyTimer.elapsed() < 15000)
                QTest::qWait(50);
            if (client.roles()->roleAt(0).stateText != QStringLiteral("Ready")) {
                // Platform-specific stalls surface here (CI runners included):
                // dump every role's live truth plus the core's own output
                // before failing, or the failure is undiagnosable.
                QString states;
                for (int row = 0; row < client.roles()->rowCount(); ++row) {
                    const RoleSnapshot role = client.roles()->roleAt(row);
                    states += QStringLiteral("%1=%2/%3 desired=%4 connected=%5 generation=%6 operation=%7 routeReady=%8 validation=%9 error=%10; ")
                                  .arg(role.id, role.state, role.stateText)
                                  .arg(role.desiredEnabled)
                                  .arg(role.sessionConnected)
                                  .arg(role.generation)
                                  .arg(role.operation)
                                  .arg(role.routeReady)
                                  .arg(role.validationReason)
                                  .arg(role.lastError);
                }
                qWarning("%s", qPrintable(QStringLiteral("role 0 never reached Ready within 15s: %1")
                                              .arg(states)));
                qWarning("%s", qPrintable(QStringLiteral("client gate: safe=%1 managed=%2 authority=%3 last command=%4")
                                              .arg(client.safeToMutate())
                                              .arg(client.managedMode())
                                              .arg(client.routeAuthorityReady())
                                              .arg(client.lastCommandError())));
                qWarning("%s", qPrintable(QStringLiteral("core output: %1").arg(fixture.output())));
            }
        }
        QCOMPARE(client.roles()->roleAt(0).stateText, QStringLiteral("Ready"));
        const int beforeConnectAll = commandFinished.size();
        const QString connectAllRequest = client.connectAll();
        QVERIFY(!connectAllRequest.isEmpty());
        commandTimer.restart();
        int connectAllCompletion = -1;
        while ((connectAllCompletion = commandCompletionIndex(commandFinished, beforeConnectAll,
                                                               QStringLiteral("ConnectAll"), connectAllRequest)) < 0 &&
               commandTimer.elapsed() < 5000)
            QTest::qWait(25);
        QVERIFY2(connectAllCompletion >= 0,
                 qPrintable(QStringLiteral("ConnectAll produced no completion: %1; safe=%2 managed=%3 authority=%4")
                                .arg(client.lastCommandError())
                                .arg(client.safeToMutate())
                                .arg(client.managedMode())
                                .arg(client.routeAuthorityReady())));
        const QList<QVariant> connectAllResult = commandFinished.at(connectAllCompletion);
        QVERIFY2(connectAllResult.at(2).toBool(), qPrintable(connectAllResult.at(3).toString()));
        QElapsedTimer lifecycleTimer;
        lifecycleTimer.start();
        while (!allRoles(client, QStringLiteral("Ready")) && lifecycleTimer.elapsed() < 20000)
            QTest::qWait(50);
        if (!allRoles(client, QStringLiteral("Ready"))) {
            QString states;
            for (int row = 0; row < client.roles()->rowCount(); ++row) {
                const RoleSnapshot role = client.roles()->roleAt(row);
                states += QStringLiteral("%1=%2/%3 connected=%4 error=%5; ")
                              .arg(role.id, role.state, role.stateText)
                              .arg(role.sessionConnected)
                              .arg(role.lastError);
            }
            QFAIL(qPrintable(QStringLiteral("roles did not become ready: %1\ncore stderr: %2")
                                 .arg(states, fixture.output())));
        }
        QVERIFY(client.revision() > initialRevision);

        const int beforeDisconnect = commandFinished.size();
        const QString disconnectRequest = client.disconnectAll();
        QVERIFY(!disconnectRequest.isEmpty());
        QTRY_VERIFY_WITH_TIMEOUT(commandCompletionIndex(commandFinished, beforeDisconnect,
                                                         QStringLiteral("DisconnectAll"), disconnectRequest) >= 0, 20000);
        const int disconnected = commandCompletionIndex(commandFinished, beforeDisconnect,
                                                        QStringLiteral("DisconnectAll"), disconnectRequest);
        QVERIFY2(commandFinished.at(disconnected).at(2).toBool(),
                 qPrintable(commandFinished.at(disconnected).at(3).toString()));
        QTRY_VERIFY_WITH_TIMEOUT(allRoles(client, QStringLiteral("Stopped")), 10000);

        // Profile switch round-trips through the real control transport.
        const int beforeSwitch = commandFinished.size();
        const QString switchRequest = client.setActiveProfile(QStringLiteral("work"));
        QVERIFY(!switchRequest.isEmpty());
        QTRY_VERIFY_WITH_TIMEOUT(commandCompletionIndex(commandFinished, beforeSwitch,
                                                         QStringLiteral("SetActiveProfile"), switchRequest) >= 0, 20000);
        const int switched = commandCompletionIndex(commandFinished, beforeSwitch,
                                                   QStringLiteral("SetActiveProfile"), switchRequest);
        QVERIFY2(commandFinished.at(switched).at(2).toBool(),
                 qPrintable(commandFinished.at(switched).at(3).toString()));
        QTRY_COMPARE_WITH_TIMEOUT(client.activeProfile(), QStringLiteral("work"), 20000);
        client.setActiveProfile(QStringLiteral("default"));
        QTRY_COMPARE_WITH_TIMEOUT(client.activeProfile(), QStringLiteral("default"), 5000);
    }

    void coreRestartDisablesThenRestoresCommands()
    {
        QString coreBinary, toadBinary, error;
        QVERIFY2(UiTest::LiveCoreFixture::resolveBinaries(&coreBinary, &toadBinary, &error),
                 qPrintable(error));
        UiTest::LiveCoreFixture fixture(coreBinary, toadBinary);
        QVERIFY2(fixture.start(&error), qPrintable(error));

        RealCoreClient client(fixture.socketPath(), nullptr);
        QTRY_VERIFY_WITH_TIMEOUT(client.commandChannelReady(), 5000);

        // Killing the core closes the channel: no stale actionable truth may
        // survive the socket.
        fixture.stop();
        QTRY_COMPARE_WITH_TIMEOUT(client.coreState(), QStringLiteral("Unavailable"), 5000);
        QCOMPARE(client.commandChannelReady(), false);
        QCOMPARE(client.safeToMutate(), false);
        QCOMPARE(client.safeToDisconnect(), false);
        QCOMPARE(client.startupReady(), false);

        QVERIFY2(fixture.restart(&error), qPrintable(error));

        // The client redials and re-negotiates on its own: commands open only
        // after the new connection's authoritative snapshot.
        QTRY_VERIFY_WITH_TIMEOUT(client.commandChannelReady(), 10000);
        QCOMPARE(client.coreState(), QStringLiteral("Ready"));
        QVERIFY(client.revision() > 0);
        QSignalSpy commandFinished(&client, &CoreBackend::commandFinished);
        QVERIFY(commandFinished.isValid());
        const int beforeConnectAll = commandFinished.size();
        const QString connectAllRequest = client.connectAll();
        QVERIFY(!connectAllRequest.isEmpty());
        QElapsedTimer commandTimer;
        commandTimer.start();
        int connectAllCompletion = -1;
        while ((connectAllCompletion = commandCompletionIndex(commandFinished, beforeConnectAll,
                                                               QStringLiteral("ConnectAll"), connectAllRequest)) < 0 &&
               commandTimer.elapsed() < 5000)
            QTest::qWait(25);
        QVERIFY2(connectAllCompletion >= 0,
                 qPrintable(QStringLiteral("ConnectAll after restart produced no completion: %1; safe=%2 managed=%3 authority=%4")
                                .arg(client.lastCommandError())
                                .arg(client.safeToMutate())
                                .arg(client.managedMode())
                                .arg(client.routeAuthorityReady())));
        const QList<QVariant> connectAllResult = commandFinished.at(connectAllCompletion);
        QVERIFY2(connectAllResult.at(2).toBool(), qPrintable(connectAllResult.at(3).toString()));
        QTRY_VERIFY_WITH_TIMEOUT(client.aggregateState() == QStringLiteral("Ready"), 15000);
    }
};

QTEST_MAIN(RealCoreEndToEndTest)
#include "RealCoreEndToEndTest.moc"
