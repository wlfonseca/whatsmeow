package wam

// Event is a WAM event ready to be committed.
type Event struct {
	ID     uint16
	Weight int
	Fields []Field
}

// mediaTypes maps the enc "mediatype" attribute to MEDIA_TYPE (WAWebBackendJobsCommon.getMetricMediaType).
// Attributes not listed here make the event be skipped instead of reported with a wrong type.
var mediaTypes = map[string]int{
	"": MediaTypeNone, "image": 2, "video": 3, "audio": 4, "ptt": 5, "location": 6, "vcard": 7, "document": 8,
	"url": 9, "call": 10, "gif": 11, "contact_array": 13, "livelocation": 14, "profile_pic": 15, "sticker": 16,
}

// MediaType converts the enc "mediatype" attribute. The second result is false when the type is not mapped.
func MediaType(attr string) (int, bool) {
	v, ok := mediaTypes[attr]
	return v, ok
}

// CiphertextType converts the enc "type" attribute.
func CiphertextType(attr string) (int, bool) {
	switch attr {
	case "msg":
		return CiphertextMessage, true
	case "pkmsg":
		return CiphertextPreKey, true
	case "skmsg":
		return CiphertextSenderKey, true
	}
	return 0, false
}

// SendParams describes one ciphertext produced for a recipient device (WAWebPostE2eMessageSendMetric).
type SendParams struct {
	CiphertextType int
	Destination    int
	ReceiverDevice int // E2E_DEVICE_TYPE of the recipient device
	IsLid          bool
	RetryCount     int
	MediaType      int
	Success        bool
	FailureReason  *int
}

// E2eMessageSend builds the event with the fields in the order the web client sets them.
func E2eMessageSend(p SendParams) Event {
	weight := WeightE2eMessageSend
	if !p.Success {
		weight = WeightE2eMessageSendFail
	}
	f := []Field{
		{sendE2eCiphertextVer, CiphertextVersion},
		{sendIsLid, p.IsLid},
		{sendRetryCount, p.RetryCount},
		{sendEditType, EditTypeNotEdited},
		{sendBotType, BotTypeUnknown},
		{sendE2eDestination, p.Destination},
		{sendE2eReceiverDevType, p.ReceiverDevice},
		{sendE2eCiphertextType, p.CiphertextType},
	}
	if p.FailureReason != nil {
		f = append(f, Field{sendE2eFailureReason, *p.FailureReason})
	}
	f = append(f, Field{sendMessageMediaType, p.MediaType}, Field{sendE2eSuccessful, p.Success})
	return Event{ID: EventE2eMessageSend, Weight: weight, Fields: f}
}

// RecvParams describes one received ciphertext (WAWebPostE2eMessageRecvMetric).
type RecvParams struct {
	CiphertextType int
	Destination    int
	SenderDevice   int // E2E_DEVICE_TYPE of the sending device
	IsLid          bool
	RetryCount     int
	MediaType      int
	Success        bool
	FailureReason  *int
}

// E2eMessageRecv builds the event; a successful receive is sampled 1 in 1000, a failure always goes out.
func E2eMessageRecv(p RecvParams) Event {
	weight := WeightE2eMessageRecv
	if !p.Success {
		weight = WeightE2eMessageRecvFail
	}
	f := []Field{
		{recvE2eCiphertextType, p.CiphertextType},
		{recvE2eCiphertextVer, CiphertextVersion},
	}
	if p.FailureReason != nil {
		f = append(f, Field{recvE2eFailureReason, *p.FailureReason})
	}
	f = append(f,
		Field{recvE2eSuccessful, p.Success},
		Field{recvMessageMediaType, p.MediaType},
		Field{recvRetryCount, p.RetryCount},
		Field{recvEditType, EditTypeNotEdited},
		Field{recvBotType, BotTypeUnknown},
		Field{recvE2eDestination, p.Destination},
		Field{recvE2eSenderType, p.SenderDevice},
		Field{recvIsLid, p.IsLid},
	)
	return Event{ID: EventE2eMessageRecv, Weight: weight, Fields: f}
}
