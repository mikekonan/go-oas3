module example

go 1.27

require (
	github.com/go-chi/chi/v5 v5.5.0
	github.com/go-ozzo/ozzo-validation/v4 v4.3.0
	github.com/google/uuid v1.6.0
	github.com/mikekonan/go-oas3/v2 v2.0.0
	github.com/mikekonan/go-types/v2 v2.0.27
	github.com/spf13/cast v1.9.2
)

require github.com/asaskevich/govalidator v0.0.0-20210307081110-f21760c49a8d // indirect

replace github.com/mikekonan/go-oas3/v2 => ../
