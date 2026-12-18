package wam

// Global attribute ids (WAWebWamGlobals, regular channel).
const (
	GlobalAppVersion          uint16 = 17
	GlobalAppBuild            uint16 = 1657
	GlobalAppIsBetaRelease    uint16 = 21
	GlobalDeviceClassif       uint16 = 14507
	GlobalPlatform            uint16 = 11
	GlobalWebcEnv             uint16 = 633
	GlobalWebcRevision        uint16 = 18491
	GlobalWebcWebPlatform     uint16 = 899
	GlobalEventTime           uint16 = 47
	GlobalNumCPU              uint16 = 10317
	GlobalBrowser             uint16 = 779
	GlobalBrowserVersion      uint16 = 295
	GlobalDeviceName          uint16 = 13
	GlobalDeviceVersion       uint16 = 4505
	GlobalOSVersion           uint16 = 15
	GlobalWebcPhoneAppVersion uint16 = 1005
)

// Enum values used by the globals (WAWebWamEnum*).
const (
	PlatformWebClient    = 8
	AppBuildRelease      = 4
	WebcEnvProd          = 0
	WebcWebPlatformWeb   = 1
	DeviceClassifDesktop = 4
)

// Event ids and field ids (WAWebE2eMessageSendWamEvent, WAWebE2eMessageRecvWamEvent).
const (
	EventE2eMessageSend uint16 = 476
	EventE2eMessageRecv uint16 = 478
)

// Sampling weights the production web client uses (third entry of the event definition).
const (
	WeightE2eMessageSend     = 20
	WeightE2eMessageSendFail = 1
	WeightE2eMessageRecv     = 1000
	WeightE2eMessageRecvFail = 1
)

// E2eMessageSend fields.
const (
	sendE2eSuccessful      uint16 = 1
	sendE2eFailureReason   uint16 = 2
	sendRetryCount         uint16 = 3
	sendE2eDestination     uint16 = 4
	sendE2eCiphertextType  uint16 = 5
	sendE2eCiphertextVer   uint16 = 6
	sendMessageMediaType   uint16 = 7
	sendIsLid              uint16 = 12
	sendEditType           uint16 = 14
	sendBotType            uint16 = 17
	sendE2eReceiverDevType uint16 = 19
)

// E2eMessageRecv fields.
const (
	recvE2eSuccessful     uint16 = 1
	recvE2eFailureReason  uint16 = 2
	recvRetryCount        uint16 = 3
	recvE2eDestination    uint16 = 4
	recvE2eCiphertextType uint16 = 5
	recvE2eCiphertextVer  uint16 = 6
	recvMessageMediaType  uint16 = 7
	recvE2eSenderType     uint16 = 8
	recvIsLid             uint16 = 11
	recvEditType          uint16 = 13
	recvBotType           uint16 = 19
)

// Enum values (WAWebWamEnum*).
const (
	CiphertextMessage     = 0
	CiphertextPreKey      = 1
	CiphertextSenderKey   = 2
	DestinationIndividual = 0
	DestinationGroup      = 1
	DestinationList       = 2
	DestinationStatus     = 3
	DestinationChannel    = 4
	DeviceMyPrimary       = 1
	DeviceOtherPrimary    = 2
	DeviceMyCompanion     = 3
	DeviceOtherCompanion  = 4
	EditTypeNotEdited     = 0
	BotTypeUnknown        = 0
	MediaTypeNone         = 1
	// FailureUntrustedIdentity and FailureNoSession are E2E_FAILURE_REASON values.
	FailureUntrustedIdentity = 5
	FailureNoSession         = 6
	// CiphertextVersion is CIPHERTEXT_VERSION in WAWebBackendJobsCommon.
	CiphertextVersion = 2
)
