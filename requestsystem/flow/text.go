package flow

// Everything people read. A record is shown to its requester, to the household
// and to approvers, so no text speaks to one of them.
const (
	textNotSetUp = "HolyArrs is not set up."

	name4K = "4K"
	text4K = "Ask for the 4K version of a title."

	formCreate   = "Request this title"
	formChange   = "Change this request"
	formSubmit   = "Request"
	fieldSeasons = "Seasons"
	helpSeasons  = "Leave this empty for the whole show."
	fieldVersion = "Version"
	nameStandard = "Standard"
	nameSeason   = "Season %d"
	nameSpecials = "Specials"
	seasonHere   = "Already in the library."

	refusedMany       = "That is more than 30 seasons. Ask for the whole show instead."
	refusedHere       = "This is already in the library."
	refusedOpen       = "This is already requested."
	refusedLimit      = "The limit for requests is used up for now."
	refusedPermission = "This profile may not request this."
	refusedApproval   = "This request still needs approval."

	confirmCancel  = "Cancel this request?"
	confirmOrdered = "Cancel this request? HolyArrs may still go on with it."

	textWaits      = "HolyArrs can't be reached right now. The request goes out when it answers."
	textNotAllowed = "The profile that requested this may not request it at the moment."
	textSending    = "The request is on its way to HolyArrs."
	textUnclear    = "HolyArrs did not confirm the request. It is being checked."
	textHasIt      = "HolyArrs already has this. It is done once it is in the library."
	textReady      = "HolyArrs has everything. It is done once it is in the library."

	labelDone    = "I'm done with this"
	labelUndo    = "I still want this"
	refusedOther = "Only the person who requested this can do that."

	// These are details, because others can see the label of a request.
	// The last two are in the past, because somebody can request more later.
	textPressed  = "Marked done by the person who requested it."
	textWillTell = "HolyArrs is told once everyone who requested it is done."
	textUntold   = "Everyone who had requested this was done with it. HolyArrs has not confirmed the message yet."
	textSent     = "Everyone who had requested this was done with it, and HolyArrs has been told."

	reasonDeclined = "Declined in HolyArrs."
	reasonAccount  = "HolyArrs did not accept the plugin's account. An administrator has to check the settings."
	reasonRejected = "HolyArrs could not take this request."
	reasonGone     = "The request no longer exists in HolyArrs."
	reasonServer   = "This request went to another HolyArrs server than the one in the settings."
	reasonVersion  = "HolyArrs answered with another version than the one requested."
	reasonFailed   = "HolyArrs could not finish this request."
)

// labels are the words for the steps of an order that is under way.
var labels = map[Step]string{
	Asked:       "Waiting for approval in HolyArrs",
	Adding:      "Being added",
	Searching:   "Being searched for",
	Downloading: "Downloading",
	Importing:   "Moving to the library",
	Waiting:     "No release found so far",
	NotOut:      "Not released yet",
	NeedsAdmin:  "Needs a decision in HolyArrs",
	NotFollowed: "On hold in HolyArrs",
}
