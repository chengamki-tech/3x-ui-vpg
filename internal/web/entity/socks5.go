package entity

// Socks5Exit is one exit in the bridge's static proxy pool (SOCKS5 or HTTPS).
// The bridge never returns its credentials, so the panel cannot leak them.
type Socks5Exit struct {
	Id         string `json:"id" example:"us-ca-san-diego-01"`
	Country    string `json:"country" example:"US"`
	Region     string `json:"region" example:"CA"`
	City       string `json:"city" example:"san-diego"`
	Host       string `json:"host" example:"proxy.example.com"`
	Port       int    `json:"port" example:"7159"`
	Scheme     string `json:"scheme,omitempty" example:"https"`
	HintExitIp string `json:"hintExitIp" example:"203.0.113.9"`
	InUse      bool   `json:"inUse" example:"true"`
}

// Socks5ExitInput is one link (socks5:// or https://) to add; region and city only name the exit.
type Socks5ExitInput struct {
	ProxyUrl string `json:"proxyUrl" form:"proxyUrl" validate:"required" example:"socks5://user:pass@proxy.example.com:7159"`
	Country  string `json:"country" form:"country" validate:"required,len=2" example:"US"`
	Region   string `json:"region" form:"region" example:"CA"`
	City     string `json:"city" form:"city" example:"San Diego"`
}

// Socks5ImportRequest adds several links at once; each is accepted or
// rejected on its own.
type Socks5ImportRequest struct {
	Exits []Socks5ExitInput `json:"exits" form:"exits" validate:"required,min=1,max=500,dive"`
}

// Socks5Rejection names a refused input line by its index in the request.
type Socks5Rejection struct {
	Index int    `json:"index" example:"1"`
	Error string `json:"error" example:"duplicate_endpoint"`
}

// Socks5ImportResult lists the ids the bridge added and the lines it refused.
type Socks5ImportResult struct {
	Added    []string          `json:"added"`
	Rejected []Socks5Rejection `json:"rejected"`
}
